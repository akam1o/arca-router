// Package frr implements the FRR southbound plugin for the config engine.
// It translates ConfigDiff operations into FRR configuration updates.
package frr

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	pkgfrr "github.com/akam1o/arca-router/pkg/frr"
)

// FRRPlugin implements engine.Plugin for FRR routing daemon operations.
type FRRPlugin struct {
	mu             sync.Mutex
	applier        pkgfrr.Applier
	log            *slog.Logger
	healthCheck    func(context.Context) error
	softRefreshBGP func(context.Context, *pkgfrr.Config) error

	statusReader    pkgfrr.VRRPStatusReader
	bfdStatusReader pkgfrr.BFDStatusReader
	statusCancel    context.CancelFunc
	vrrpStatus      VRRPOperationalStatus
	bfdStatus       BFDOperationalStatus
	bgpPeers        unicastPeers
	bgpStatus       BGPStatus
	track           *VRRPTrack

	currentConfig     string
	rollbackConfig    string
	hasRollbackConfig bool
	currentFRRConfig  *pkgfrr.Config
	rollbackFRRConfig *pkgfrr.Config
}

// NewFRRPlugin creates a new FRR plugin that writes frr.conf and applies it
// with frr-reload.py.
func NewFRRPlugin(log *slog.Logger) *FRRPlugin {
	return &FRRPlugin{
		applier:         pkgfrr.NewFileApplier(pkgfrr.NewReloader()),
		log:             log.With("plugin", "frr"),
		healthCheck:     defaultFRRHealthCheck,
		softRefreshBGP:  pkgfrr.SoftRefreshBGP,
		statusReader:    pkgfrr.NewVtyshVRRPStatusReader(),
		bfdStatusReader: pkgfrr.NewVtyshBFDStatusReader(),
	}
}

func (p *FRRPlugin) Name() string { return "frr" }

func (p *FRRPlugin) Init(ctx context.Context) error {
	// FRR is driven through frr.conf and vtysh, so no persistent connection is needed.
	statusCtx, cancel := context.WithCancel(ctx)
	p.mu.Lock()
	p.statusCancel = cancel
	p.mu.Unlock()
	go p.runVRRPStatusLoop(statusCtx)
	go p.runBFDStatusLoop(statusCtx)
	if p.track != nil {
		go p.runVRRPTrack(statusCtx)
	}
	go p.runOriginRevalidation(statusCtx)
	return nil
}

// FRR 10.3's incremental RTR callback skips destinations without any
// accepted paths. Periodically reconsider those peers' retained routes.
func (p *FRRPlugin) runOriginRevalidation(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			p.mu.Lock()
			cfg := p.currentFRRConfig
			p.mu.Unlock()
			refresh, cancel := context.WithTimeout(ctx, 30*time.Second)
			err := pkgfrr.RefreshOriginPolicies(refresh, cfg)
			cancel()
			if err != nil && ctx.Err() == nil {
				p.log.Warn("RPKI inbound refresh failed", slog.Any("error", err))
			}
		}
	}
}

func (p *FRRPlugin) Close() error {
	p.mu.Lock()
	cancel := p.statusCancel
	p.statusCancel = nil
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

func (p *FRRPlugin) HealthCheck(ctx context.Context) error {
	p.mu.Lock()
	healthCheck := p.healthCheck
	cfg := p.currentFRRConfig
	p.mu.Unlock()

	if healthCheck == nil {
		healthCheck = defaultFRRHealthCheck
	}
	if err := healthCheck(ctx); err != nil {
		return fmt.Errorf("check FRR backend: %w", err)
	}
	if cfg == nil {
		return nil
	}

	vrrpStatus := p.checkVRRPOperationalStatus(ctx, cfg)
	bfdStatus := p.checkBFDOperationalStatus(ctx, cfg)
	p.mu.Lock()
	if cfg == p.currentFRRConfig {
		if !vrrpStatus.LastRun.Before(p.vrrpStatus.LastRun) {
			p.publishVRRPLocked(vrrpStatus, false)
		}
		if !bfdStatus.LastRun.Before(p.bfdStatus.LastRun) {
			p.bfdStatus = bfdStatus
		}
	}
	p.mu.Unlock()

	if err := frrHealthStatusError("VRRP", vrrpStatus.LastError, vrrpStatus.Issues); err != nil {
		return err
	}
	if err := frrHealthStatusError("BFD", bfdStatus.LastError, bfdStatus.Issues); err != nil {
		return err
	}
	return nil
}

func defaultFRRHealthCheck(ctx context.Context) error {
	_, err := pkgfrr.ShowRunningConfig(ctx)
	return err
}

func frrHealthStatusError(name, lastError string, issues []string) error {
	if lastError != "" {
		return fmt.Errorf("check FRR %s status: %s", name, lastError)
	}
	if len(issues) > 0 {
		return fmt.Errorf("check FRR %s status: %s", name, issues[0])
	}
	return nil
}

// ValidateChanges validates that routing configuration changes are feasible.
func (p *FRRPlugin) ValidateChanges(ctx context.Context, diff *engine.ConfigDiff) error {
	if diff == nil {
		return nil
	}
	if !hasFRRRelevantChanges(diff) {
		return nil
	}
	_, _, err := generateFRRArtifacts(p.buildFullConfig(diff))
	return err
}

// ApplyChanges regenerates frr.conf and applies it with frr-reload.py.
func (p *FRRPlugin) ApplyChanges(ctx context.Context, diff *engine.ConfigDiff) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	// Only regenerate FRR config if routing-related changes occurred
	if !hasFRRRelevantChanges(diff) {
		p.log.Debug("No routing-related changes, skipping FRR reload")
		return nil
	}

	// Build the full RouterConfig needed for FRR generation
	// We need the complete new config, not just the diff, because FRR config
	// generation is whole-file based. The diff tells us *whether* to regenerate.
	newCfg := p.buildFullConfig(diff)

	frrConfig, configContent, err := generateFRRArtifacts(newCfg)
	if err != nil {
		return err
	}

	previousConfig := p.currentConfig
	previousFRRConfig := p.currentFRRConfig
	hasRollbackConfig := previousConfig != "" || previousFRRConfig != nil
	if previousConfig == "" && diff.OldConfig != nil {
		if oldFRRConfig, oldConfigContent, oldErr := generateFRRArtifacts(diff.OldConfig); oldErr == nil {
			previousConfig = oldConfigContent
			previousFRRConfig = oldFRRConfig
			hasRollbackConfig = true
		}
	}

	p.rollbackConfig = previousConfig
	p.rollbackFRRConfig = previousFRRConfig
	p.hasRollbackConfig = hasRollbackConfig

	if err := p.applier.ApplyConfig(ctx, configContent, frrConfig); err != nil {
		return fmt.Errorf("apply FRR config: %w", err)
	}

	if p.softRefreshBGP != nil && (diff.BGPChanged || diff.PolicyChanged || diff.RoutingInstancesChanged) {
		if err := p.softRefreshBGP(ctx, frrConfig); err != nil {
			// The configuration is applied; peers converge on their next update.
			p.log.Warn("BGP soft refresh after FRR apply failed", slog.Any("error", err))
		}
	}

	p.currentConfig = configContent
	p.currentFRRConfig = frrConfig
	p.resetBGPMonitor()
	p.publishVRRPLocked(p.checkVRRPOperationalStatus(ctx, frrConfig), true)
	p.bfdStatus = p.checkBFDOperationalStatus(ctx, frrConfig)

	p.log.Info("FRR configuration applied",
		slog.Int("config_length", len(configContent)),
		slog.Bool("bfd_changed", diff.BFDChanged),
		slog.Bool("bgp_changed", diff.BGPChanged),
		slog.Bool("ospf_changed", diff.OSPFChanged),
		slog.Bool("ospf3_changed", diff.OSPF3Changed),
	)
	p.logVRRPStatus(p.vrrpStatus)
	p.logBFDStatus(p.bfdStatus)

	return nil
}

// VRRPOperationalStatus returns the latest observed FRR VRRP runtime status.
func (p *FRRPlugin) VRRPOperationalStatus() VRRPOperationalStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	return cloneVRRPOperationalStatus(p.vrrpStatus)
}

// BFDOperationalStatus returns the latest observed FRR BFD runtime status.
func (p *FRRPlugin) BFDOperationalStatus() BFDOperationalStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	return cloneBFDOperationalStatus(p.bfdStatus)
}

func generateFRRArtifacts(cfg *model.RouterConfig) (*pkgfrr.Config, string, error) {
	legacyCfg := cfg.ToLegacyConfig()
	frrConfig, err := pkgfrr.GenerateFRRConfig(legacyCfg)
	if err != nil {
		return nil, "", fmt.Errorf("generate FRR config: %w", err)
	}
	configContent, err := pkgfrr.GenerateFRRConfigFile(frrConfig)
	if err != nil {
		return nil, "", fmt.Errorf("generate FRR config file: %w", err)
	}
	return frrConfig, configContent, nil
}

// RollbackChanges reverts to the previous FRR configuration.
func (p *FRRPlugin) RollbackChanges(ctx context.Context, diff *engine.ConfigDiff) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	rollbackConfig := p.rollbackConfig
	rollbackFRRConfig := p.rollbackFRRConfig
	hasRollbackConfig := p.hasRollbackConfig
	if rollbackFRRConfig == nil && diff != nil && diff.OldConfig != nil {
		if oldFRRConfig, oldConfigContent, oldErr := generateFRRArtifacts(diff.OldConfig); oldErr == nil {
			rollbackFRRConfig = oldFRRConfig
			if rollbackConfig == "" {
				rollbackConfig = oldConfigContent
			}
			hasRollbackConfig = true
		}
	}
	if !hasRollbackConfig {
		p.log.Warn("No previous FRR config for rollback")
		return nil
	}

	if err := p.applier.ApplyConfig(ctx, rollbackConfig, rollbackFRRConfig); err != nil {
		return fmt.Errorf("rollback FRR config: %w", err)
	}
	p.currentConfig = rollbackConfig
	p.currentFRRConfig = rollbackFRRConfig
	p.resetBGPMonitor()
	p.publishVRRPLocked(p.checkVRRPOperationalStatus(ctx, rollbackFRRConfig), true)
	p.bfdStatus = p.checkBFDOperationalStatus(ctx, rollbackFRRConfig)

	p.log.Info("FRR configuration rolled back")
	p.logVRRPStatus(p.vrrpStatus)
	p.logBFDStatus(p.bfdStatus)
	return nil
}

// buildFullConfig reconstructs the complete RouterConfig from the diff's new state.
// This is needed because FRR generates the entire config file, not incremental changes.
func (p *FRRPlugin) buildFullConfig(diff *engine.ConfigDiff) *model.RouterConfig {
	if diff.NewConfig != nil {
		return diff.NewConfig
	}

	cfg := model.NewRouterConfig()

	// System
	if diff.NewSystem != nil {
		cfg.System = diff.NewSystem
	} else if diff.OldSystem != nil {
		cfg.System = diff.OldSystem
	}

	// Routing
	if diff.NewRouting != nil {
		cfg.Routing = diff.NewRouting
	} else if diff.OldRouting != nil {
		cfg.Routing = diff.OldRouting
	}

	// Protocols
	cfg.Protocols = &model.ProtocolsConfig{}
	if diff.NewBFD != nil {
		cfg.Protocols.BFD = diff.NewBFD
	} else if diff.OldBFD != nil && !diff.BFDChanged {
		cfg.Protocols.BFD = diff.OldBFD
	}
	if diff.NewBGP != nil {
		cfg.Protocols.BGP = diff.NewBGP
	} else if diff.OldBGP != nil && !diff.BGPChanged {
		cfg.Protocols.BGP = diff.OldBGP
	}
	if diff.NewEVPN != nil {
		cfg.Protocols.EVPN = diff.NewEVPN
	} else if diff.OldEVPN != nil && !diff.EVPNChanged {
		cfg.Protocols.EVPN = diff.OldEVPN
	}
	if diff.NewOSPF != nil {
		cfg.Protocols.OSPF = diff.NewOSPF
	} else if diff.OldOSPF != nil && !diff.OSPFChanged {
		cfg.Protocols.OSPF = diff.OldOSPF
	}
	if diff.NewOSPF3 != nil {
		cfg.Protocols.OSPF3 = diff.NewOSPF3
	} else if diff.OldOSPF3 != nil && !diff.OSPF3Changed {
		cfg.Protocols.OSPF3 = diff.OldOSPF3
	}
	if diff.NewVRRP != nil {
		cfg.Protocols.VRRP = diff.NewVRRP
	} else if diff.OldVRRP != nil && !diff.VRRPChanged {
		cfg.Protocols.VRRP = diff.OldVRRP
	}

	// Policy
	if diff.NewPolicy != nil {
		cfg.Policy = diff.NewPolicy
	} else if diff.OldPolicy != nil && !diff.PolicyChanged {
		cfg.Policy = diff.OldPolicy
	}

	if diff.NewRoutingInstances != nil {
		cfg.RoutingInstances = diff.NewRoutingInstances
	} else if diff.OldRoutingInstances != nil && !diff.RoutingInstancesChanged {
		cfg.RoutingInstances = diff.OldRoutingInstances
	}

	// Static routes
	if diff.NewStaticRoutes != nil {
		if cfg.Routing == nil {
			cfg.Routing = &model.RoutingConfig{}
		}
		cfg.Routing.StaticRoutes = diff.NewStaticRoutes
	} else if diff.OldStaticRoutes != nil && !diff.StaticRoutesChanged {
		if cfg.Routing == nil {
			cfg.Routing = &model.RoutingConfig{}
		}
		cfg.Routing.StaticRoutes = diff.OldStaticRoutes
	}

	return cfg
}

func hasFRRRelevantChanges(diff *engine.ConfigDiff) bool {
	if diff == nil {
		return false
	}
	return diff.BFDChanged ||
		diff.ISISChanged ||
		diff.LDPChanged ||
		diff.BGPChanged ||
		diff.EVPNChanged ||
		diff.OSPFChanged ||
		diff.OSPF3Changed ||
		diff.StaticRoutesChanged ||
		diff.PolicyChanged ||
		diff.RoutingChanged ||
		diff.SystemChanged ||
		diff.VRRPChanged ||
		diff.RoutingInstancesChanged ||
		hasFRRRelevantInterfaceChanges(diff)
}

func hasFRRRelevantInterfaceChanges(diff *engine.ConfigDiff) bool {
	if len(diff.InterfacesAdded) > 0 || len(diff.InterfacesRemoved) > 0 {
		return true
	}
	for _, change := range diff.InterfacesChanged {
		if len(change.AddressesAdded) > 0 || len(change.AddressesRemoved) > 0 {
			return true
		}
	}
	return false
}
