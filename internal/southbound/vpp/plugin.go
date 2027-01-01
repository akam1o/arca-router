// Package vpp implements the VPP southbound plugin for the config engine.
// It translates ConfigDiff operations into VPP API calls via govpp.
package vpp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/config"
	"github.com/akam1o/arca-router/pkg/device"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

const (
	vppQoSCapabilityErrorMessage     = "failed to detect VPP QoS capabilities"
	vppLCPReconciliationErrorMessage = "failed to check VPP LCP reconciliation"
)

// VPPPlugin implements engine.Plugin for VPP dataplane operations.
type VPPPlugin struct {
	mu         sync.RWMutex
	client     pkgvpp.Client
	lcpManager *pkgvpp.LCPStateManager
	hwConfig   *device.HardwareConfig
	log        *slog.Logger

	// ifaceIndex maps Junos interface name → VPP sw_if_index
	ifaceIndex  map[string]uint32
	etherUndo   []func(context.Context) error
	filters     map[string][]pkgvpp.AppliedFilter
	flow        flowState
	vpn         vpnFIB
	vpnSaved    vpnFIB
	vpnPath     string
	segmentPath string
	counterPath string
	checkpoint  counterCheckpoint
	bonds       map[string][]string

	// vxlanIfIndex maps EVPN VNI → VPP VXLAN tunnel sw_if_index
	vxlanIfIndex       map[int]uint32
	evpnSync           map[int]*dynamicVNI
	evpnCommand        func(context.Context, string, ...string) ([]byte, error)
	stopReconciliation func()
	vppPID             uint32
	recoveryPID        uint32
	recoveryStarted    time.Time
	recoveryMu         sync.Mutex
	recoveryStatus     RecoveryStatus
	recoveryNeighbors  []netip.Addr
	replayAccess       map[int]*evpnAccess
	replayPairs        map[uint32]string
	resumeEVPN         bool

	// appliedAddrs tracks addresses applied per interface for rollback
	appliedAddrs map[uint32][]*net.IPNet

	// removedInterfaces tracks interfaces disabled during the last apply.
	removedInterfaces map[string]uint32

	// applyFailureRolledBack is set when ApplyChanges already restored its own
	// partial changes before returning an error.
	applyFailureRolledBack bool

	lcpReconciliation LCPReconciliationStatus
	qosCapabilities   QoSCapabilityStatus
}

// LCPReconciliationStatus is the latest VPP LCP cache reconciliation result.
type LCPReconciliationStatus struct {
	LastRun         time.Time
	PairCount       int
	Inconsistencies []string
	LastError       string
}

// QoSCapabilityStatus is the latest VPP class-of-service capability result.
type QoSCapabilityStatus struct {
	LastCheck    time.Time
	Capabilities pkgvpp.QoSCapabilities
	LastError    string
}

// NewVPPPlugin creates a new VPP plugin.
func NewVPPPlugin(client pkgvpp.Client, hwConfig *device.HardwareConfig, log *slog.Logger) *VPPPlugin {
	if hwConfig == nil {
		hwConfig = &device.HardwareConfig{}
	}
	if log == nil {
		log = slog.Default()
	}

	return &VPPPlugin{
		client:            client,
		lcpManager:        pkgvpp.NewLCPStateManager(client),
		hwConfig:          hwConfig,
		log:               log.With("plugin", "vpp"),
		ifaceIndex:        make(map[string]uint32),
		filters:           make(map[string][]pkgvpp.AppliedFilter),
		bonds:             make(map[string][]string),
		vxlanIfIndex:      make(map[int]uint32),
		evpnSync:          make(map[int]*dynamicVNI),
		appliedAddrs:      make(map[uint32][]*net.IPNet),
		removedInterfaces: make(map[string]uint32),
	}
}

func (p *VPPPlugin) Name() string { return "vpp" }

func (p *VPPPlugin) Init(ctx context.Context) error {
	if err := p.client.Connect(ctx); err != nil {
		return fmt.Errorf("vpp connect: %w", err)
	}
	if probe, ok := p.client.(processProbe); ok {
		pid, err := probe.ProcessID(ctx)
		if err != nil {
			_ = p.client.Close()
			return fmt.Errorf("identify VPP: %w", err)
		}
		p.vppPID = pid
	}
	if err := p.discoverInterfaces(ctx); err != nil {
		p.log.Warn("Failed to list existing interfaces", slog.Any("error", err))
	}
	return nil
}

func (p *VPPPlugin) discoverInterfaces(ctx context.Context) error {
	// Sync LCP state from VPP
	syncErr := p.lcpManager.Sync(ctx)
	if syncErr != nil {
		p.log.Warn("LCP state sync failed, continuing", slog.Any("error", syncErr))
	}
	if p.replayAccess != nil {
		// A fresh replay already has the complete pair inventory. A cache
		// miss through Get would dump the entire table again for each port.
		p.replayPairs = make(map[uint32]string)
		pairs := p.lcpManager.List()
		if syncErr != nil {
			// Sync also reports persistence warnings. Require a live
			// inventory before deciding which pairs belong to this attempt.
			var err error
			pairs, err = p.client.ListLCPInterfaces(ctx)
			if err != nil {
				return fmt.Errorf("verify LCP inventory before replay: %w", err)
			}
		}
		for _, pair := range pairs {
			p.replayPairs[pair.VPPSwIfIndex] = pair.LinuxIfName
		}
	}
	p.updateQoSCapabilities(ctx)

	// Build interface index from existing VPP interfaces
	existing, err := p.client.ListInterfaces(ctx)
	for _, iface := range existing {
		if iface.PCIAddress == "" {
			continue
		}
		for _, hw := range p.hwConfig.Interfaces {
			if hw.PCI == iface.PCIAddress {
				p.ifaceIndex[hw.Name] = iface.SwIfIndex
				break
			}
		}
	}

	if p.replayPairs == nil {
		p.updateLCPReconciliation(ctx)
	}
	return err
}

func (p *VPPPlugin) Close() error {
	if p.stopReconciliation != nil {
		p.stopReconciliation()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	ctx := context.Background()
	probeErr := p.checkProcess(ctx)
	if probeErr == nil {
		p.checkpointCounters(ctx)
	}
	err := probeErr
	retain := make(map[string]bool)
	for _, v := range p.evpnSync {
		if v.plan.managedL3 && len(v.irb.routes) > 0 {
			retain[v.plan.routingInstance] = true
			p.log.Info("Retaining live EVPN tenant for startup recovery", "vrf", v.plan.routingInstance)
		}
	}
	for _, v := range p.evpnSync {
		if retain[v.plan.routingInstance] {
			continue
		}
		if p.resumeEVPN && v.resumed {
			continue // a later startup step failed; leave inherited state intact
		}
		if probeErr != nil {
			// The old indices may now belong to unrelated interfaces.
			if v.access != nil {
				v.access.attached = false
				v.subif = 0
				v.access.bvi, v.access.address, v.access.address6 = 0, nil, nil
				err = errors.Join(err, p.removeAccess(ctx, v))
			}
			continue
		}
		err = errors.Join(err, p.removeDynamicVNI(ctx, v))
	}
	return errors.Join(err, p.client.Close())
}

func (p *VPPPlugin) HealthCheck(ctx context.Context) error {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.vppPID != 0 {
		return p.checkProcess(ctx)
	}
	_, err := p.client.GetVersion(ctx)
	return err
}

// ValidateChanges checks if the proposed interface changes are feasible.
func (p *VPPPlugin) ValidateChanges(ctx context.Context, diff *engine.ConfigDiff) error {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if diff == nil {
		return nil
	}
	if err := p.validateEVPNChanges(diff); err != nil {
		return err
	}
	if diff.SegmentRoutingChanged {
		if _, ok := p.client.(pkgvpp.SegmentClient); !ok {
			return errors.New("VPP segment routing unavailable")
		}
		if diff.NewConfig != nil {
			if err := diff.NewConfig.ToLegacyConfig().ValidateSegmentRouting(); err != nil {
				return err
			}
		}
	}
	if diff.NAT64Changed {
		if err := diff.NewConfig.ToLegacyConfig().ValidateNAT64(); err != nil {
			return err
		}
		if _, ok := p.client.(pkgvpp.NAT64Client); !ok {
			return errors.New("VPP NAT64 unavailable")
		}
	}
	if diff.NAT44Changed {
		if err := diff.NewConfig.ToLegacyConfig().ValidateNAT44(); err != nil {
			return err
		}
		if _, ok := p.client.(pkgvpp.NAT44Client); !ok {
			return errors.New("VPP NAT44 unavailable")
		}
	}
	if diff.IPFIXChanged {
		if err := diff.NewConfig.ToLegacyConfig().ValidateIPFIX(); err != nil {
			return err
		}
		if _, ok := p.client.(pkgvpp.IPFIXClient); !ok {
			return errors.New("VPP IPFIX unavailable")
		}
	}
	if hasEthernet(diff.OldConfig) || hasEthernet(diff.NewConfig) {
		if err := checkEthernetChange(diff); err != nil {
			return err
		}
	}
	// Validate added interfaces exist in hardware config
	for name, i := range diff.InterfacesAdded {
		if (i == nil || !i.LACP) && !p.hasHardwareConfig(name) {
			return fmt.Errorf("interface %s: not found in hardware configuration", name)
		}
	}

	if diff.RoutingInstancesChanged {
		if _, err := routingInstancePlanMap(diff.NewRoutingInstances); err != nil {
			return err
		}
	}
	if diff.ClassOfServiceChanged {
		bindings, err := classOfServiceBindingMap(diff.NewClassOfService)
		if err != nil {
			return err
		}
		for name, profile := range bindings {
			if config.UsesHTB(profile.SchedulerMap) {
				hw := p.getHardwareConfig(name)
				if hw == nil || hw.Driver != "af_packet" || !hw.QDisc {
					return fmt.Errorf("%s requires af_packet with qdisc: true on %s", profile.SchedulerMap, name)
				}
			}
		}
	}

	// Validate addresses on changed interfaces
	for _, change := range diff.InterfacesChanged {
		for _, addr := range change.AddressesAdded {
			if _, _, err := net.ParseCIDR(addr.Address); err != nil {
				return fmt.Errorf("interface %s: invalid address %s: %w", change.Name, addr.Address, err)
			}
		}
	}

	return nil
}

// ApplyChanges applies interface, LCP, and address changes to VPP.
func (p *VPPPlugin) ApplyChanges(ctx context.Context, diff *engine.ConfigDiff) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.checkProcess(ctx); err != nil {
		p.applyFailureRolledBack = true
		return fmt.Errorf("VPP unavailable for apply: %w", err)
	}
	if err := p.checkIRBDrain(diff); err != nil {
		p.applyFailureRolledBack = true
		return err
	}

	// Track changes for potential rollback
	var rollbackOps []func(context.Context) error
	p.removedInterfaces = make(map[string]uint32)
	p.applyFailureRolledBack = false
	p.etherUndo = nil
	ether := hasEthernet(diff.OldConfig) || hasEthernet(diff.NewConfig)
	snapshots := filterSnapshots{}
	if ether {
		if err := checkEthernetChange(diff); err != nil {
			return p.rollbackApplyError(ctx, err, nil)
		}
		diff = engine.ComputeDiff(expandUnits(diff.OldConfig), expandUnits(diff.NewConfig))
	}

	// Remove dependent steering and labels before changing any ports.
	changeSR := diff.SegmentRoutingChanged && !p.resumeSegments(diff)
	if changeSR {
		if err := p.changeSegments(ctx, diff.OldConfig, diff.NewConfig, false, &rollbackOps); err != nil {
			return p.rollbackApplyError(ctx, err, rollbackOps)
		}
	}
	// Service labels must not outlive their VRF or be redirected to a
	// different tenant when a table ID is reused by this commit.
	drainVPN := len(p.vpn.labels)+len(p.vpn.paths) != 0 &&
		(diff.RoutingInstancesChanged || diff.MPLSChanged || diff.BGPChanged || len(diff.InterfacesRemoved) != 0)
	if drainVPN {
		if err := p.drainVPN(ctx, &rollbackOps); err != nil {
			return p.rollbackApplyError(ctx, err, rollbackOps)
		}
	}
	// Retire the old classifier before its interface index can disappear.
	if p.flow.binding != flowBindingFor(diff.NewConfig) {
		if err := p.changeFlowRates(ctx, flowState{}, &rollbackOps); err != nil {
			return p.rollbackApplyError(ctx, err, rollbackOps)
		}
	}
	// 1. Create new interfaces
	added := portOrder(diff.InterfacesAdded, false)
	for _, name := range added {
		ifaceCfg := diff.InterfacesAdded[name]
		if portKind(name, ifaceCfg) != 0 {
			continue
		}
		if err := p.createPort(ctx, name, ifaceCfg, diff.NewConfig, &rollbackOps); err != nil {
			return p.rollbackApplyError(ctx, fmt.Errorf("create interface %s: %w", name, err), rollbackOps)
		}
	}
	if ether {
		staged, err := p.stageTags(ctx, diff.OldConfig, diff.NewConfig, &rollbackOps)
		if err != nil {
			return p.rollbackApplyError(ctx, err, rollbackOps)
		}
		if err := p.changeMembers(ctx, diff.OldConfig, diff.NewConfig, &rollbackOps); err != nil {
			return p.rollbackApplyError(ctx, err, rollbackOps)
		}
		old, err := p.retireUnits(ctx, diff.OldConfig, diff.NewConfig, &rollbackOps, snapshots)
		if err != nil {
			return p.rollbackApplyError(ctx, err, rollbackOps)
		}
		if old != diff.OldConfig {
			diff = engine.ComputeDiff(old, diff.NewConfig)
			added = portOrder(diff.InterfacesAdded, false)
		}
		for _, name := range added {
			iface := diff.InterfacesAdded[name]
			if idx, ok := staged[name]; ok {
				p.ifaceIndex[name] = idx
				rollbackOps = append(rollbackOps, func(ctx context.Context) error {
					delete(p.ifaceIndex, name)
					return p.client.SetInterfaceDown(ctx, idx)
				})
				continue
			}
			if portKind(name, iface) != 0 {
				if err := p.createPort(ctx, name, iface, diff.NewConfig, &rollbackOps); err != nil {
					return p.rollbackApplyError(ctx, fmt.Errorf("create interface %s: %w", name, err), rollbackOps)
				}
			}
		}
		if err := p.updateFilters(ctx, diff, &rollbackOps, false, snapshots); err != nil {
			return p.rollbackApplyError(ctx, err, rollbackOps)
		}
		for _, name := range added {
			if portKind(name, diff.InterfacesAdded[name]) == 2 {
				if err := p.client.SetInterfaceUp(ctx, p.ifaceIndex[name]); err != nil {
					return p.rollbackApplyError(ctx, err, rollbackOps)
				}
			}
		}
	}

	tableAddressHandled := make(map[string]bool)
	if diff.RoutingInstancesChanged {
		var err error
		tableAddressHandled, err = p.applyRoutingInstanceChanges(ctx, diff, &rollbackOps, false)
		if err != nil {
			return p.rollbackApplyError(ctx, fmt.Errorf("update routing instance tables: %w", err), rollbackOps)
		}
	}

	for name, ifaceCfg := range diff.InterfacesAdded {
		if tableAddressHandled[name] {
			continue
		}
		swIfIndex, ok := p.ifaceIndex[name]
		if !ok {
			return p.rollbackApplyError(ctx, fmt.Errorf("interface %s not found in VPP", name), rollbackOps)
		}
		if err := p.applyAddresses(ctx, swIfIndex, ifaceCfg, &rollbackOps); err != nil {
			return p.rollbackApplyError(ctx, fmt.Errorf("apply interface %s addresses: %w", name, err), rollbackOps)
		}
	}

	// 2. Apply address changes on existing interfaces
	for _, change := range diff.InterfacesChanged {
		if tableAddressHandled[change.Name] {
			continue
		}
		if err := p.applyInterfaceChanges(ctx, change, &rollbackOps); err != nil {
			return p.rollbackApplyError(ctx, fmt.Errorf("update interface %s: %w", change.Name, err), rollbackOps)
		}
	}

	// 3. Apply MPLS forwarding state before interfaces are removed.
	if diff.ISISChanged && diff.NewConfig != nil && diff.NewConfig.Protocols != nil && diff.NewConfig.Protocols.ISIS != nil {
		if err := p.client.EnsureISISPunt(ctx); err != nil {
			return p.rollbackApplyError(ctx, fmt.Errorf("prepare IS-IS control plane: %w", err), rollbackOps)
		}
	}
	if diff.MPLSChanged {
		if err := p.applyMPLSChanges(ctx, diff.OldMPLS, diff.NewMPLS, &rollbackOps); err != nil {
			return p.rollbackApplyError(ctx, fmt.Errorf("update MPLS interfaces: %w", err), rollbackOps)
		}
	}

	if changeSR {
		if err := p.changeSegments(ctx, diff.NewConfig, diff.OldConfig, true, &rollbackOps); err != nil {
			return p.rollbackApplyError(ctx, err, rollbackOps)
		}
	}
	if diff.NAT64Changed {
		if err := p.applyNAT64(ctx, diff, &rollbackOps); err != nil {
			return p.rollbackApplyError(ctx, fmt.Errorf("update NAT64: %w", err), rollbackOps)
		}
	}
	if diff.NAT44Changed {
		if err := p.applyNAT44(ctx, diff, &rollbackOps); err != nil {
			return p.rollbackApplyError(ctx, fmt.Errorf("update NAT44: %w", err), rollbackOps)
		}
	}
	if diff.IPFIXChanged {
		if err := p.applyIPFIX(ctx, diff, &rollbackOps); err != nil {
			return p.rollbackApplyError(ctx, fmt.Errorf("update IPFIX: %w", err), rollbackOps)
		}
	}
	// 4. Apply class-of-service profile bindings before interfaces are removed.
	if diff.ClassOfServiceChanged {
		if err := p.applyClassOfServiceChanges(ctx, diff.OldClassOfService, diff.NewClassOfService, &rollbackOps); err != nil {
			return p.rollbackApplyError(ctx, fmt.Errorf("update class-of-service interfaces: %w", err), rollbackOps)
		}
	}

	if diff.VRRPChanged && diff.NewVRRP != nil && len(diff.NewVRRP.Groups) > 0 {
		p.warnIfVPPVRRPPluginLoaded(ctx)
	}
	if diff.VRRPChanged {
		if err := p.applyVRRPAccess(ctx, diff.OldVRRP, diff.NewVRRP, &rollbackOps); err != nil {
			return p.rollbackApplyError(ctx, fmt.Errorf("update VRRP access: %w", err), rollbackOps)
		}
	}

	// 5. Apply EVPN/VXLAN overlay state before interfaces are removed.
	if evpnPlansChanged(diff) {
		if err := p.applyEVPNChanges(ctx, diff, &rollbackOps); err != nil {
			return p.rollbackApplyError(ctx, fmt.Errorf("update EVPN/VXLAN dataplane: %w", err), rollbackOps)
		}
	}

	if diff.RoutingInstancesChanged {
		if err := p.deleteStaleRoutingInstanceTables(ctx, diff, &rollbackOps); err != nil {
			return p.rollbackApplyError(ctx, fmt.Errorf("delete routing instance tables: %w", err), rollbackOps)
		}
	}

	// 6. Remove interfaces (remove addresses, LCP, then disable)
	if ether {
		if err := p.updateFilters(ctx, diff, &rollbackOps, true, snapshots); err != nil {
			return p.rollbackApplyError(ctx, err, rollbackOps)
		}
	}
	for _, name := range removedPortOrder(diff) {
		if err := p.removePort(ctx, name, diff.OldConfig, &rollbackOps); err != nil {
			return p.rollbackApplyError(ctx, fmt.Errorf("remove interface %s: %w", name, err), rollbackOps)
		}
	}

	if p.flow.binding != flowBindingFor(diff.NewConfig) {
		old := p.flow
		binding := flowBindingFor(diff.NewConfig)
		p.flow = flowState{binding: binding, recoverRates: p.resumeEVPN && binding.peer != ""}
		rollbackOps = append(rollbackOps, func(context.Context) error { p.flow = old; return nil })
	}
	if changeSR && p.segmentPath != "" && p.vppPID != 0 {
		if err := p.saveSegments(diff.NewConfig); err != nil {
			return p.rollbackApplyError(ctx, err, rollbackOps)
		}
		rollbackOps = append(rollbackOps, func(context.Context) error { return p.saveSegments(diff.OldConfig) })
	}
	// A reverse diff cannot distinguish adopted Linux VRFs from new devices.
	if drainVPN || ether || diff.RoutingInstancesChanged || diff.VRRPChanged || diff.SegmentRoutingChanged || diff.NAT64Changed || diff.NAT44Changed || diff.IPFIXChanged || diff.ClassOfServiceChanged {
		p.etherUndo = rollbackOps
		p.checkpointCounters(ctx)
	}
	p.updateLCPReconciliationLocked(ctx)
	if p.replayAccess != nil {
		// Do not publish partial state or undo operations on reused indexes
		// if another restart occurred during this replay.
		if err := p.checkProcess(ctx); err != nil {
			return fmt.Errorf("verify VPP replay: %w", err)
		}
		if p.lcpReconciliation.LastError != "" || len(p.lcpReconciliation.Inconsistencies) != 0 {
			return p.rollbackApplyError(ctx, errors.New("LCP state did not converge during VPP replay"), rollbackOps)
		}
	}
	return nil
}

func (p *VPPPlugin) applyIPFIX(ctx context.Context, diff *engine.ConfigDiff, undo *[]func(context.Context) error) error {
	c, ok := p.client.(pkgvpp.IPFIXClient)
	if !ok {
		return errors.New("IPFIX unavailable")
	}
	var bindings [2]pkgvpp.IPFIXBinding
	for n, cfg := range []*model.RouterConfig{diff.OldConfig, diff.NewConfig} {
		if f := cfg.IPFIX; f != nil {
			ports := make(map[uint32]string, len(f.Interfaces))
			for name, family := range f.Interfaces {
				idx := p.ifaceIndex[name]
				if idx == 0 || ports[idx] != "" {
					return fmt.Errorf("missing or duplicate IPFIX interface %s", name)
				}
				ports[idx] = family
			}
			bindings[n] = pkgvpp.IPFIXBinding{Source: f.Source, Collector: f.Collector, Port: f.Port, Interfaces: ports}
		}
	}
	old, next := bindings[0], bindings[1]
	changed, err := c.ChangeIPFIX(ctx, old, next, p.resumeEVPN && len(old.Interfaces) == 0)
	if changed {
		*undo = append(*undo, func(ctx context.Context) error {
			_, err := c.ChangeIPFIX(ctx, next, old, false)
			return err
		})
	}
	return err
}

// RollbackChanges undoes previously applied VPP changes.
func (p *VPPPlugin) RollbackChanges(ctx context.Context, diff *engine.ConfigDiff) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.applyFailureRolledBack {
		p.applyFailureRolledBack = false
		p.checkpointCounters(ctx)
		p.updateLCPReconciliationLocked(ctx)
		return nil
	}
	if err := p.checkProcess(ctx); err != nil {
		return fmt.Errorf("cannot roll back on a different VPP instance: %w", err)
	}
	if p.etherUndo != nil {
		ops := p.etherUndo
		p.etherUndo = nil
		err := p.executeRollback(ctx, ops)
		if err == nil {
			p.checkpointCounters(ctx)
		}
		p.updateLCPReconciliationLocked(ctx)
		return err
	}

	var rollbackErr error
	if diff.MPLSChanged {
		for _, name := range mplsAddedInterfaces(diff.OldMPLS, diff.NewMPLS) {
			if err := p.setMPLSInterface(ctx, name, false); err != nil {
				rollbackErr = errors.Join(rollbackErr, fmt.Errorf("disable MPLS interface %s: %w", name, err))
			}
		}
	}

	for _, name := range diff.InterfacesRemoved {
		swIfIndex, ok := p.removedInterfaces[name]
		if !ok {
			continue
		}
		p.ifaceIndex[name] = swIfIndex
		if err := p.client.SetInterfaceUp(ctx, swIfIndex); err != nil {
			rollbackErr = errors.Join(rollbackErr, fmt.Errorf("restore interface %s up: %w", name, err))
		}
		if linuxName, err := pkgvpp.ConvertJunosToLinuxName(name); err == nil {
			if err := p.lcpManager.Create(ctx, swIfIndex, linuxName, name); err != nil {
				rollbackErr = errors.Join(rollbackErr, fmt.Errorf("restore LCP interface %s: %w", name, err))
			}
		}
	}

	if diff.ClassOfServiceChanged {
		if err := p.applyClassOfServiceChanges(ctx, diff.NewClassOfService, diff.OldClassOfService, nil); err != nil {
			rollbackErr = errors.Join(rollbackErr, fmt.Errorf("restore class-of-service interfaces: %w", err))
		}
	}

	if evpnPlansChanged(diff) {
		if err := p.applyEVPNChanges(ctx, reverseEVPNDiff(diff), nil); err != nil {
			rollbackErr = errors.Join(rollbackErr, fmt.Errorf("restore EVPN/VXLAN dataplane: %w", err))
		}
	}

	// Reverse of ApplyChanges: remove added addresses, re-add removed addresses.
	for name, ifaceCfg := range diff.InterfacesAdded {
		swIfIndex, ok := p.ifaceIndex[name]
		if !ok {
			continue
		}
		if err := p.deleteConfiguredAddresses(ctx, swIfIndex, ifaceCfg); err != nil {
			rollbackErr = errors.Join(rollbackErr, fmt.Errorf("remove configured addresses for interface %s: %w", name, err))
		}
		if err := p.client.DeleteLCPInterface(ctx, swIfIndex); err != nil {
			rollbackErr = errors.Join(rollbackErr, fmt.Errorf("delete LCP interface %s: %w", name, err))
		}
		if err := p.client.SetInterfaceDown(ctx, swIfIndex); err != nil {
			rollbackErr = errors.Join(rollbackErr, fmt.Errorf("set interface %s down: %w", name, err))
		}
		delete(p.ifaceIndex, name)
	}

	tableAddressHandled := make(map[string]bool)
	if diff.RoutingInstancesChanged {
		var err error
		tableAddressHandled, err = p.applyRoutingInstanceChanges(ctx, &engine.ConfigDiff{
			OldConfig:           diff.NewConfig,
			NewConfig:           diff.OldConfig,
			OldRoutingInstances: diff.NewRoutingInstances,
			NewRoutingInstances: diff.OldRoutingInstances,
		}, nil, true)
		if err != nil {
			rollbackErr = errors.Join(rollbackErr, fmt.Errorf("restore routing instance tables: %w", err))
		}
	}

	for _, change := range diff.InterfacesChanged {
		if tableAddressHandled[change.Name] {
			continue
		}
		swIfIndex, ok := p.ifaceIndex[change.Name]
		if !ok {
			continue
		}
		// Remove addresses that were added
		for _, addr := range change.AddressesAdded {
			ipNet, err := pkgvpp.ParseCIDRAddress(addr.Address)
			if err != nil {
				continue
			}
			if err := p.client.DeleteInterfaceAddress(ctx, swIfIndex, ipNet); err != nil {
				rollbackErr = errors.Join(rollbackErr, fmt.Errorf("remove added address %s from interface %s: %w", addr.Address, change.Name, err))
			}
		}
		// Re-add addresses that were removed
		for _, addr := range change.AddressesRemoved {
			ipNet, err := pkgvpp.ParseCIDRAddress(addr.Address)
			if err != nil {
				continue
			}
			if err := p.client.SetInterfaceAddress(ctx, swIfIndex, ipNet); err != nil {
				rollbackErr = errors.Join(rollbackErr, fmt.Errorf("restore removed address %s on interface %s: %w", addr.Address, change.Name, err))
			}
		}
	}

	if diff.MPLSChanged {
		for _, name := range mplsRemovedInterfaces(diff.OldMPLS, diff.NewMPLS) {
			if err := p.setMPLSInterface(ctx, name, true); err != nil {
				rollbackErr = errors.Join(rollbackErr, fmt.Errorf("enable MPLS interface %s: %w", name, err))
			}
		}
	}

	p.updateLCPReconciliationLocked(ctx)
	return rollbackErr
}

// CollectState gathers live interface state from VPP.
func (p *VPPPlugin) CollectState(ctx context.Context) (map[string]*model.InterfaceState, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if err := p.checkProcess(ctx); err != nil {
		return nil, err
	}
	interfaces, err := p.client.ListInterfaces(ctx)
	if err != nil {
		return nil, fmt.Errorf("list interfaces: %w", err)
	}
	countersByIndex, err := p.client.ListInterfaceCounters(ctx)
	if err != nil {
		p.log.Warn("Failed to list VPP interface counters", slog.Any("error", err))
	}
	queueCtx, cancel := context.WithTimeout(ctx, time.Second)
	queuesByIndex, err := p.client.ListInterfaceQueuePlacements(queueCtx)
	cancel()
	if err != nil {
		p.log.Warn("Failed to list VPP interface queue placements", slog.Any("error", err))
	}

	result := make(map[string]*model.InterfaceState)
	var lacp map[uint32]string
	if len(p.bonds) > 0 {
		lacp, err = p.client.(pkgvpp.LACPClient).LACPState(ctx)
		if err != nil {
			return nil, err
		}
	}
	for _, iface := range interfaces {
		// Find the Junos name for this interface
		junosName := p.findJunosName(iface.SwIfIndex)
		if junosName == "" {
			continue // Skip unmanaged interfaces
		}

		state := &model.InterfaceState{
			Name:       junosName,
			MAC:        iface.MAC.String(),
			QoSProfile: iface.QoSProfile,
		}
		if members := p.bonds[junosName]; len(members) > 0 {
			state.LACPMembers = map[string]string{}
			for _, m := range members {
				status := lacp[p.ifaceIndex[m]]
				if status == "" {
					status = "down"
				}
				state.LACPMembers[m] = status
			}
		}
		if filters := p.filters[junosName]; len(filters) > 0 {
			state.FilterPackets, err = p.client.(pkgvpp.FirewallClient).FilterCounters(filters)
			if err != nil {
				p.log.Warn("read filter counters", "interface", junosName, "error", err)
			}
		}
		if tableID, err := p.client.GetInterfaceTable(ctx, iface.SwIfIndex, false); err != nil {
			p.log.Warn("Failed to get VPP interface IPv4 table", slog.String("interface", junosName), slog.Any("error", err))
		} else {
			state.IPv4TableID = tableID
		}
		if tableID, err := p.client.GetInterfaceTable(ctx, iface.SwIfIndex, true); err != nil {
			p.log.Warn("Failed to get VPP interface IPv6 table", slog.String("interface", junosName), slog.Any("error", err))
		} else {
			state.IPv6TableID = tableID
		}
		if iface.AdminUp {
			state.AdminStatus = "up"
		} else {
			state.AdminStatus = "down"
		}
		if iface.LinkUp {
			state.OperStatus = "up"
		} else {
			state.OperStatus = "down"
		}
		if counters, ok := countersByIndex[iface.SwIfIndex]; ok {
			state.Counters = &model.InterfaceCounters{
				RxPackets: counters.RxPackets,
				TxPackets: counters.TxPackets,
				RxBytes:   counters.RxBytes,
				TxBytes:   counters.TxBytes,
				RxErrors:  counters.RxErrors,
				TxErrors:  counters.TxErrors,
				Drops:     counters.Drops,
			}
		}
		if queues, ok := queuesByIndex[iface.SwIfIndex]; ok {
			state.Queues = modelInterfaceQueues(queues)
		}
		result[junosName] = state
	}

	return result, nil
}

func modelInterfaceQueues(queues pkgvpp.InterfaceQueuePlacements) *model.InterfaceQueues {
	if len(queues.Rx) == 0 && len(queues.Tx) == 0 {
		return nil
	}
	result := &model.InterfaceQueues{
		Rx: make([]model.InterfaceRxQueue, 0, len(queues.Rx)),
		Tx: make([]model.InterfaceTxQueue, 0, len(queues.Tx)),
	}
	for _, queue := range queues.Rx {
		result.Rx = append(result.Rx, model.InterfaceRxQueue{
			QueueID:  queue.QueueID,
			WorkerID: queue.WorkerID,
			Mode:     queue.Mode,
		})
	}
	for _, queue := range queues.Tx {
		result.Tx = append(result.Tx, model.InterfaceTxQueue{
			QueueID: queue.QueueID,
			Shared:  queue.Shared,
			Threads: append([]uint32(nil), queue.Threads...),
		})
	}
	return result
}

// LCPReconciliationStatus returns a copy of the latest LCP reconciliation result.
func (p *VPPPlugin) LCPReconciliationStatus() LCPReconciliationStatus {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return cloneLCPReconciliationStatus(p.lcpReconciliation)
}

// QoSCapabilityStatus returns a copy of the latest class-of-service capability result.
func (p *VPPPlugin) QoSCapabilityStatus() QoSCapabilityStatus {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return cloneQoSCapabilityStatus(p.qosCapabilities)
}

// --- Internal helpers ---

func (p *VPPPlugin) hasHardwareConfig(name string) bool {
	if p == nil || p.hwConfig == nil {
		return false
	}
	for _, hw := range p.hwConfig.Interfaces {
		if hw.Name == name {
			return true
		}
	}
	return false
}

func (p *VPPPlugin) getHardwareConfig(name string) *device.PhysicalInterface {
	if p == nil || p.hwConfig == nil {
		return nil
	}
	for i := range p.hwConfig.Interfaces {
		if p.hwConfig.Interfaces[i].Name == name {
			return &p.hwConfig.Interfaces[i]
		}
	}
	return nil
}

func (p *VPPPlugin) createInterface(ctx context.Context, name string, ifaceCfg *model.InterfaceConfig, rollback *[]func(context.Context) error) error {
	hw := p.getHardwareConfig(name)
	if hw == nil {
		return fmt.Errorf("no hardware config for %s", name)
	}
	if swIfIndex, ok := p.ifaceIndex[name]; ok {
		// The interface survived a daemon restart; Init matched it by PCI tag.
		return p.adoptExistingInterface(ctx, name, swIfIndex, rollback)
	}

	// Determine interface type
	var ifaceType pkgvpp.InterfaceType
	var deviceInstance string
	switch hw.Driver {
	case "avf":
		ifaceType = pkgvpp.InterfaceTypeAVF
		deviceInstance = hw.PCI
	case "rdma":
		ifaceType = pkgvpp.InterfaceTypeRDMA
		linuxIfName, err := pkgvpp.GetLinuxIfNameFromPCI(hw.PCI)
		if err != nil {
			return fmt.Errorf("PCI resolve for RDMA: %w", err)
		}
		deviceInstance = linuxIfName
	case "af_packet":
		ifaceType = pkgvpp.InterfaceTypeAFPacket
		linuxIfName, err := pkgvpp.GetLinuxIfNameFromPCI(hw.PCI)
		if err != nil {
			return fmt.Errorf("PCI resolve for AF_PACKET: %w", err)
		}
		deviceInstance = linuxIfName
	default:
		return fmt.Errorf("unsupported driver: %s", hw.Driver)
	}

	// Create VPP interface
	vppIface, err := p.client.CreateInterface(ctx, &pkgvpp.CreateInterfaceRequest{
		Type:           ifaceType,
		DeviceInstance: deviceInstance,
		QDisc:          hw.QDisc,
		PCIAddress:     hw.PCI,
		Name:           name,
		NumRxQueues:    1,
		NumTxQueues:    1,
	})
	if err != nil {
		return err
	}

	p.ifaceIndex[name] = vppIface.SwIfIndex
	linuxName, nameErr := pkgvpp.ConvertJunosToLinuxName(name)
	*rollback = append(*rollback, func(ctx context.Context) error {
		var rollbackErr error
		if p.replayAccess != nil {
			if nameErr == nil {
				rollbackErr = p.undoReplayPair(ctx, vppIface.SwIfIndex, linuxName)
			}
		} else if err := p.client.DeleteLCPInterface(ctx, vppIface.SwIfIndex); err != nil {
			rollbackErr = fmt.Errorf("delete LCP interface %s: %w", name, err)
		}
		if err := p.client.SetInterfaceDown(ctx, vppIface.SwIfIndex); err != nil {
			rollbackErr = errors.Join(rollbackErr, fmt.Errorf("set interface %s down: %w", name, err))
		}
		delete(p.ifaceIndex, name)
		return rollbackErr
	})

	// Set interface up
	if err := p.client.SetInterfaceUp(ctx, vppIface.SwIfIndex); err != nil {
		return fmt.Errorf("set up: %w", err)
	}

	// Create LCP pair
	if nameErr != nil {
		p.log.Warn("LCP name conversion failed", slog.String("interface", name), slog.Any("error", nameErr))
	} else {
		if err := p.lcpManager.Create(ctx, vppIface.SwIfIndex, linuxName, name); err != nil {
			if p.replayAccess != nil && !p.hasReplayPair(vppIface.SwIfIndex, linuxName) {
				return fmt.Errorf("restore LCP pair %s: %w", name, err)
			}
			p.log.Warn("LCP creation failed", slog.String("interface", name), slog.Any("error", err))
		}
	}

	return nil
}

// vrrpPluginDetector is implemented by VPP clients that can tell whether
// VPP's own VRRP plugin is loaded.
type vrrpPluginDetector interface {
	VRRPPluginLoaded(ctx context.Context) (bool, error)
}

func (p *VPPPlugin) warnIfVPPVRRPPluginLoaded(ctx context.Context) {
	detector, ok := p.client.(vrrpPluginDetector)
	if !ok {
		return
	}
	loaded, err := detector.VRRPPluginLoaded(ctx)
	if err != nil || !loaded {
		return
	}
	p.log.Warn("VPP vrrp_plugin.so is loaded and drops VRRP adverts before they reach FRR; disable it in /etc/vpp/startup.conf (plugins { plugin vrrp_plugin.so { disable } })")
}

// A failed add can leave no pair at all, or fail after creating the TAP.
// Check live ownership before undoing changes on a replacement VPP.
func (p *VPPPlugin) undoReplayPair(ctx context.Context, index uint32, name string) error {
	if _, existed := p.replayPairs[index]; existed {
		return nil
	}
	pairs, err := p.client.ListLCPInterfaces(ctx)
	if err != nil {
		return fmt.Errorf("verify rollback pair %s: %w", name, err)
	}
	for _, pair := range pairs {
		if pair.VPPSwIfIndex != index {
			continue
		}
		if pair.LinuxIfName != name {
			return fmt.Errorf("refusing to remove foreign LCP pair %s", pair.LinuxIfName)
		}
		if err := p.checkProcess(ctx); err != nil {
			return err
		}
		return p.lcpManager.Delete(ctx, index)
	}
	return nil
}

func (p *VPPPlugin) hasReplayPair(index uint32, name string) bool {
	// Create can report a persistence warning after the pair was created.
	for _, pair := range p.lcpManager.List() {
		if pair.VPPSwIfIndex == index && pair.LinuxIfName == name {
			return true
		}
	}
	return false
}

func (p *VPPPlugin) adoptExistingInterface(ctx context.Context, name string, swIfIndex uint32, rollback *[]func(context.Context) error) error {
	linuxName, err := pkgvpp.ConvertJunosToLinuxName(name)
	if existing, found := p.replayPairs[swIfIndex]; found && existing != linuxName {
		return fmt.Errorf("refusing to replace foreign LCP pair %s on %s", existing, name)
	}
	if err := p.client.SetInterfaceUp(ctx, swIfIndex); err != nil {
		return fmt.Errorf("set up: %w", err)
	}
	if _, found := p.replayPairs[swIfIndex]; found {
		return nil
	}
	if p.replayPairs == nil {
		if pair, lookupErr := p.lcpManager.Get(ctx, swIfIndex); lookupErr == nil {
			if p.replayAccess != nil && pair.LinuxIfName != linuxName {
				return fmt.Errorf("unexpected LCP pair %s on %s", pair.LinuxIfName, name)
			}
			return nil
		}
	}
	if err != nil {
		p.log.Warn("LCP name conversion failed", slog.String("interface", name), slog.Any("error", err))
		return nil
	}
	if p.replayAccess != nil {
		*rollback = append(*rollback, func(ctx context.Context) error {
			return p.undoReplayPair(ctx, swIfIndex, linuxName)
		})
	}
	if err := p.lcpManager.Create(ctx, swIfIndex, linuxName, name); err != nil {
		if p.replayAccess != nil && !p.hasReplayPair(swIfIndex, linuxName) {
			return fmt.Errorf("restore LCP pair %s: %w", name, err)
		}
		p.log.Warn("LCP creation failed", slog.String("interface", name), slog.Any("error", err))
	}
	return nil
}

func (p *VPPPlugin) applyInterfaceChanges(ctx context.Context, change *engine.InterfaceChange, rollback *[]func(context.Context) error) error {
	swIfIndex, ok := p.ifaceIndex[change.Name]
	if !ok {
		return fmt.Errorf("interface %s not found in VPP", change.Name)
	}

	// Remove old addresses
	for _, addr := range change.AddressesRemoved {
		ipNet, err := pkgvpp.ParseCIDRAddress(addr.Address)
		if err != nil {
			continue
		}
		if err := p.client.DeleteInterfaceAddress(ctx, swIfIndex, ipNet); err != nil {
			return fmt.Errorf("delete address %s: %w", addr.Address, err)
		}
		addrCopy := cloneIPNet(ipNet)
		*rollback = append(*rollback, func(ctx context.Context) error {
			return p.client.SetInterfaceAddress(ctx, swIfIndex, addrCopy)
		})
	}

	// Add new addresses
	for _, addr := range change.AddressesAdded {
		ipNet, err := pkgvpp.ParseCIDRAddress(addr.Address)
		if err != nil {
			return fmt.Errorf("parse CIDR %s: %w", addr.Address, err)
		}
		if err := p.client.SetInterfaceAddress(ctx, swIfIndex, ipNet); err != nil {
			return fmt.Errorf("set address %s: %w", addr.Address, err)
		}
		addrCopy := cloneIPNet(ipNet)
		*rollback = append(*rollback, func(ctx context.Context) error {
			return p.client.DeleteInterfaceAddress(ctx, swIfIndex, addrCopy)
		})
	}

	return nil
}

func (p *VPPPlugin) removeInterface(ctx context.Context, name string, rollback *[]func(context.Context) error) error {
	swIfIndex, ok := p.ifaceIndex[name]
	if !ok {
		return nil // Already gone
	}
	p.removedInterfaces[name] = swIfIndex

	// Set interface down
	if err := p.client.SetInterfaceDown(ctx, swIfIndex); err != nil {
		return fmt.Errorf("set down: %w", err)
	}
	*rollback = append(*rollback, func(ctx context.Context) error {
		p.ifaceIndex[name] = swIfIndex
		if err := p.client.SetInterfaceUp(ctx, swIfIndex); err != nil {
			return fmt.Errorf("restore interface %s up: %w", name, err)
		}
		if linuxName, err := pkgvpp.ConvertJunosToLinuxName(name); err == nil {
			if err := p.lcpManager.Create(ctx, swIfIndex, linuxName, name); err != nil {
				return fmt.Errorf("restore LCP interface %s: %w", name, err)
			}
		}
		return nil
	})

	// Remove LCP pair if it exists. LCP creation is currently best-effort, so
	// absence must not block deleting the owning interface config.
	if err := p.deleteLCPIfPresent(ctx, swIfIndex); err != nil {
		return fmt.Errorf("delete LCP interface: %w", err)
	}

	delete(p.ifaceIndex, name)
	return nil
}

func (p *VPPPlugin) applyMPLSChanges(ctx context.Context, oldMPLS, newMPLS *model.MPLSConfig, rollback *[]func(context.Context) error) error {
	for _, name := range mplsRemovedInterfaces(oldMPLS, newMPLS) {
		if err := p.setMPLSInterface(ctx, name, false); err != nil {
			return fmt.Errorf("disable %s: %w", name, err)
		}
		if rollback != nil {
			ifName := name
			*rollback = append(*rollback, func(ctx context.Context) error {
				return p.setMPLSInterface(ctx, ifName, true)
			})
		}
	}
	for _, name := range mplsAddedInterfaces(oldMPLS, newMPLS) {
		if err := p.setMPLSInterface(ctx, name, true); err != nil {
			return fmt.Errorf("enable %s: %w", name, err)
		}
		if rollback != nil {
			ifName := name
			*rollback = append(*rollback, func(ctx context.Context) error {
				return p.setMPLSInterface(ctx, ifName, false)
			})
		}
	}
	return nil
}

func (p *VPPPlugin) setMPLSInterface(ctx context.Context, name string, enabled bool) error {
	swIfIndex, ok := p.ifaceIndex[name]
	if !ok {
		return fmt.Errorf("interface %s not found in VPP", name)
	}
	if err := p.client.SetMPLSInterface(ctx, swIfIndex, enabled); err != nil {
		return err
	}
	return nil
}

type classOfServiceBindingChange struct {
	name       string
	oldProfile pkgvpp.QoSProfile
	oldSet     bool
	newProfile pkgvpp.QoSProfile
	newSet     bool
}

func (p *VPPPlugin) applyClassOfServiceChanges(ctx context.Context, oldCoS, newCoS *model.ClassOfServiceConfig, rollback *[]func(context.Context) error) error {
	oldBindings, err := classOfServiceBindingMap(oldCoS)
	if err != nil {
		return fmt.Errorf("old class-of-service: %w", err)
	}
	newBindings, err := classOfServiceBindingMap(newCoS)
	if err != nil {
		return fmt.Errorf("new class-of-service: %w", err)
	}

	policies := func(bindings map[string]pkgvpp.QoSProfile) (pkgvpp.OutputPolicies, error) {
		out := pkgvpp.OutputPolicies{}
		for name, profile := range bindings {
			if profile.PolicingRate == 0 {
				continue
			}
			idx := p.ifaceIndex[name]
			if idx == 0 || out[idx].PolicingRate != 0 {
				return nil, fmt.Errorf("missing or duplicate policer interface %s", name)
			}
			out[idx] = profile.OutputPolicer
		}
		return out, nil
	}
	old, err := policies(oldBindings)
	if err != nil {
		return err
	}
	next, err := policies(newBindings)
	if err != nil {
		return err
	}
	if !maps.Equal(old, next) {
		c, ok := p.client.(pkgvpp.PolicerClient)
		if !ok {
			return errors.New("output policing unavailable")
		}
		undo, err := c.ChangePolicers(ctx, old, next, p.resumeEVPN)
		if err != nil {
			return err
		}
		if undo != nil && rollback != nil {
			*rollback = append(*rollback, undo)
		}
	}
	for _, change := range classOfServiceBindingChanges(oldBindings, newBindings) {
		swIfIndex, ok := p.ifaceIndex[change.name]
		if !ok {
			if change.newSet || config.UsesHTB(change.oldProfile.SchedulerMap) {
				return fmt.Errorf("interface %s not found in VPP", change.name)
			}
			continue
		}
		if from, to := htbPlan(change.oldProfile), htbPlan(change.newProfile); from != to {
			iface, err := p.client.GetInterface(ctx, swIfIndex)
			if err != nil {
				return err
			}
			if !iface.QDisc || !strings.HasPrefix(iface.Name, "host-") {
				return fmt.Errorf("recreate %s with AF_PACKET qdisc enabled", change.name)
			}
			port := tcPort(strings.TrimPrefix(iface.Name, "host-"))
			changed, err := port.change(ctx, from, to, p.resumeEVPN || p.replayAccess != nil)
			if err != nil {
				return fmt.Errorf("scheduler on %s: %w", change.name, err)
			}
			if changed && rollback != nil {
				*rollback = append(*rollback, func(ctx context.Context) error { _, err := port.change(ctx, to, from, false); return err })
			}
		}
		if change.newSet {
			if err := p.client.SetQoSProfile(ctx, swIfIndex, change.newProfile); err != nil {
				return fmt.Errorf("set %s QoS profile %s: %w", change.name, change.newProfile.Name, err)
			}
		} else {
			if err := p.client.ClearQoSProfile(ctx, swIfIndex); err != nil {
				return fmt.Errorf("clear %s QoS profile: %w", change.name, err)
			}
		}
		if rollback != nil {
			swIfIndexCopy := swIfIndex
			changeCopy := change
			*rollback = append(*rollback, func(ctx context.Context) error {
				if changeCopy.oldSet {
					return p.client.SetQoSProfile(ctx, swIfIndexCopy, changeCopy.oldProfile)
				}
				return p.client.ClearQoSProfile(ctx, swIfIndexCopy)
			})
		}
	}
	return nil
}

func classOfServiceBindingMap(cfg *model.ClassOfServiceConfig) (map[string]pkgvpp.QoSProfile, error) {
	bindings := make(map[string]pkgvpp.QoSProfile)
	if cfg == nil {
		return bindings, nil
	}
	for name, fc := range cfg.ForwardingClasses {
		if fc == nil {
			return nil, fmt.Errorf("class-of-service forwarding-classes class %s is nil", name)
		}
		if fc.Queue < 0 || fc.Queue > 7 {
			return nil, fmt.Errorf("class-of-service forwarding-classes class %s: queue-num must be 0-7, got %d", name, fc.Queue)
		}
	}

	interfaceNames := make([]string, 0, len(cfg.Interfaces))
	for name := range cfg.Interfaces {
		interfaceNames = append(interfaceNames, name)
	}
	sort.Strings(interfaceNames)

	for _, name := range interfaceNames {
		iface := cfg.Interfaces[name]
		if iface == nil {
			return nil, fmt.Errorf("interface %s is nil", name)
		}
		profileName := iface.OutputTrafficControlProfile
		if profileName == "" {
			continue
		}
		profileCfg := cfg.TrafficControlProfiles[profileName]
		if profileCfg == nil {
			return nil, fmt.Errorf("class-of-service interface %s: output-traffic-control-profile %q not found", name, profileName)
		}
		if err := profileCfg.ValidateScheduler(profileCfg.SchedulerMap, profileCfg.ShapingRate, profileCfg.PolicingRate); err != nil {
			return nil, err
		}
		bindings[name] = classOfServiceQoSProfile(profileName, profileCfg, cfg.ForwardingClasses)
	}
	return bindings, nil
}

func classOfServiceQoSProfile(name string, profile *model.TrafficControlProfile, forwardingClasses map[string]*model.ForwardingClass) pkgvpp.QoSProfile {
	result := pkgvpp.QoSProfile{
		Name:          name,
		ShapingRate:   profile.ShapingRate,
		OutputPolicer: profile.OutputPolicer,
		SchedulerMap:  profile.SchedulerMap,
		HTBClasses:    profile.HTBClasses,
	}

	classNames := make([]string, 0, len(forwardingClasses))
	for className := range forwardingClasses {
		classNames = append(classNames, className)
	}
	sort.Strings(classNames)
	for _, className := range classNames {
		fc := forwardingClasses[className]
		if fc == nil {
			continue
		}
		result.Queues = append(result.Queues, pkgvpp.QoSQueue{
			ForwardingClass: className,
			Queue:           uint8(fc.Queue),
		})
	}
	return result
}

func classOfServiceBindingChanges(oldBindings, newBindings map[string]pkgvpp.QoSProfile) []classOfServiceBindingChange {
	namesSet := make(map[string]bool)
	for name := range oldBindings {
		namesSet[name] = true
	}
	for name := range newBindings {
		namesSet[name] = true
	}
	names := make([]string, 0, len(namesSet))
	for name := range namesSet {
		names = append(names, name)
	}
	sort.Strings(names)

	changes := make([]classOfServiceBindingChange, 0, len(names))
	for _, name := range names {
		oldProfile, oldSet := oldBindings[name]
		newProfile, newSet := newBindings[name]
		if oldSet != newSet || !qosProfileEqual(oldProfile, newProfile) {
			changes = append(changes, classOfServiceBindingChange{
				name:       name,
				oldProfile: oldProfile,
				oldSet:     oldSet,
				newProfile: newProfile,
				newSet:     newSet,
			})
		}
	}
	return changes
}

func qosProfileEqual(a, b pkgvpp.QoSProfile) bool {
	if a.Name != b.Name || a.HTBClasses != b.HTBClasses || a.OutputPolicer != b.OutputPolicer || a.ShapingRate != b.ShapingRate || a.SchedulerMap != b.SchedulerMap || len(a.Queues) != len(b.Queues) {
		return false
	}
	for i := range a.Queues {
		if a.Queues[i] != b.Queues[i] {
			return false
		}
	}
	return true
}

type routingInstancePlan struct {
	name       string
	tableID    uint32
	interfaces []string
}

func (p *VPPPlugin) applyRoutingInstanceChanges(ctx context.Context, diff *engine.ConfigDiff, rollback *[]func(context.Context) error, deleteStaleTables bool) (map[string]bool, error) {
	oldPlans, err := routingInstancePlanMap(diff.OldRoutingInstances)
	if err != nil {
		return nil, err
	}
	newPlans, err := routingInstancePlanMap(diff.NewRoutingInstances)
	if err != nil {
		return nil, err
	}

	for _, plan := range routingTablesToCreate(oldPlans, newPlans) {
		if err := p.addIPTablePair(ctx, plan); err != nil {
			return nil, fmt.Errorf("create routing-instance %s table %d: %w", plan.name, plan.tableID, err)
		}
		if rollback != nil {
			planCopy := plan
			*rollback = append(*rollback, func(ctx context.Context) error {
				return p.deleteIPTablePair(ctx, planCopy)
			})
		}
	}
	vrfByTable := make(map[uint32]string, len(newPlans))
	for _, plan := range newPlans {
		vrfByTable[plan.tableID] = plan.name
		if old, ok := oldPlans[plan.name]; ok && old.tableID != plan.tableID && rollback != nil {
			// Replacing the device detaches its taps, including those whose
			// individual binding changes have not yet run.
			*rollback = append(*rollback, func(ctx context.Context) error {
				if err := p.ensureLinuxVRF(ctx, old); err != nil {
					return err
				}
				var result error
				for _, name := range old.interfaces {
					result = errors.Join(result, p.setLinuxVRFMaster(ctx, name, old.name))
				}
				return result
			})
		}
		// Ensure on every apply: the device is lost on reboot while the VPP
		// table is recreated from the persisted configuration.
		_, managed := oldPlans[plan.name]
		if manager, ok := p.client.(interface {
			linuxVRFManager
			EnsureLinuxVRFTracked(context.Context, string, uint32) (bool, error)
		}); ok && rollback != nil && !managed {
			created, err := manager.EnsureLinuxVRFTracked(ctx, plan.name, plan.tableID)
			if created {
				*rollback = append(*rollback, func(ctx context.Context) error {
					return manager.DeleteLinuxVRF(ctx, plan.name)
				})
			}
			if err != nil {
				return nil, fmt.Errorf("routing-instance %s: %w", plan.name, err)
			}
		} else if err := p.ensureLinuxVRF(ctx, plan); err != nil {
			return nil, err
		}
	}

	handledAddresses := make(map[string]bool)
	oldBindings := routingInterfaceBindings(oldPlans)
	newBindings := routingInterfaceBindings(newPlans)
	for _, binding := range routingBindingChanges(oldBindings, newBindings) {
		if _, ok := p.ifaceIndex[binding.name]; !ok {
			if binding.newTable == 0 {
				handledAddresses[binding.name] = true
				continue
			}
			return nil, fmt.Errorf("interface %s not found in VPP", binding.name)
		}
		if p.interfaceInTable(ctx, binding.name, binding.newTable) {
			// Already bound, for example when the persisted configuration is
			// reapplied after a daemon restart; addresses are ensured later.
			if err := p.setLinuxVRFMaster(ctx, binding.name, vrfByTable[binding.newTable]); err != nil {
				return nil, err
			}
			continue
		}
		if err := p.removeConfiguredAddresses(ctx, diff.OldConfig, binding.name, rollback); err != nil {
			return nil, fmt.Errorf("remove addresses before binding %s to table %d: %w", binding.name, binding.newTable, err)
		}
		if err := p.setInterfaceTablePair(ctx, binding.name, binding.newTable, binding.oldTable); err != nil {
			return nil, fmt.Errorf("bind interface %s to table %d: %w", binding.name, binding.newTable, err)
		}
		// The VPP move has succeeded even if the Linux operation fails.
		if rollback != nil {
			bindingName := binding.name
			oldVRF := ""
			if oldPlan, ok := planByTable(oldPlans, binding.oldTable); ok {
				oldVRF = oldPlan.name
			}
			*rollback = append(*rollback, func(ctx context.Context) error {
				return p.setLinuxVRFMaster(ctx, bindingName, oldVRF)
			})
			bindingCopy := binding
			*rollback = append(*rollback, func(ctx context.Context) error {
				return p.setInterfaceTablePair(ctx, bindingCopy.name, bindingCopy.oldTable, bindingCopy.newTable)
			})
		}
		if err := p.setLinuxVRFMaster(ctx, binding.name, vrfByTable[binding.newTable]); err != nil {
			return nil, err
		}
		if err := p.addConfiguredAddresses(ctx, diff.NewConfig, binding.name, rollback); err != nil {
			return nil, fmt.Errorf("restore addresses after binding %s to table %d: %w", binding.name, binding.newTable, err)
		}
		handledAddresses[binding.name] = true
	}

	if deleteStaleTables {
		if err := p.deleteStaleRoutingInstanceTables(ctx, diff, rollback); err != nil {
			return nil, err
		}
	}

	return handledAddresses, nil
}

func (p *VPPPlugin) deleteStaleRoutingInstanceTables(ctx context.Context, diff *engine.ConfigDiff, rollback *[]func(context.Context) error) error {
	oldPlans, err := routingInstancePlanMap(diff.OldRoutingInstances)
	if err != nil {
		return err
	}
	newPlans, err := routingInstancePlanMap(diff.NewRoutingInstances)
	if err != nil {
		return err
	}
	for _, plan := range routingTablesToDelete(oldPlans, newPlans) {
		// Record each successful deletion before attempting the other family.
		for _, v6 := range []bool{true, false} {
			table := pkgvpp.IPTable{ID: plan.tableID, Name: plan.name, IsIPv6: v6}
			if err := p.client.DeleteIPTable(ctx, table); err != nil {
				return fmt.Errorf("delete routing-instance %s table %d (IPv6=%t): %w", plan.name, plan.tableID, v6, err)
			}
			if rollback != nil {
				*rollback = append(*rollback, func(ctx context.Context) error {
					return p.client.AddIPTable(ctx, table)
				})
			}
		}
		// A renumbered VRF already has its replacement device under this name.
		if _, retained := newPlans[plan.name]; retained {
			continue
		}
		if manager, ok := p.client.(linuxVRFManager); ok {
			if rollback != nil {
				*rollback = append(*rollback, func(ctx context.Context) error {
					return p.ensureLinuxVRF(ctx, plan)
				})
			}
			if err := manager.DeleteLinuxVRF(ctx, plan.name); err != nil {
				return err
			}
		}
	}
	return nil
}

// linuxVRFManager is implemented by VPP clients that manage the Linux VRF
// devices FRR and linux-nl use for routing instances.
type linuxVRFManager interface {
	EnsureLinuxVRF(ctx context.Context, name string, tableID uint32) error
	SetLinuxVRFMaster(ctx context.Context, linuxIfName, vrfName string) error
	DeleteLinuxVRF(ctx context.Context, name string) error
}

func (p *VPPPlugin) ensureLinuxVRF(ctx context.Context, plan routingInstancePlan) error {
	manager, ok := p.client.(linuxVRFManager)
	if !ok {
		return nil
	}
	if err := manager.EnsureLinuxVRF(ctx, plan.name, plan.tableID); err != nil {
		return fmt.Errorf("routing-instance %s: %w", plan.name, err)
	}
	return nil
}

// setLinuxVRFMaster moves the LCP tap of an interface into the Linux VRF of
// its routing instance, or back to the default VRF when vrfName is empty.
func (p *VPPPlugin) setLinuxVRFMaster(ctx context.Context, name, vrfName string) error {
	if strings.Contains(name, ".") {
		return nil // Routed units are VPP-only; the parent LCP stays in its VRF.
	}
	manager, ok := p.client.(linuxVRFManager)
	if !ok {
		return nil
	}
	linuxName, err := pkgvpp.ConvertJunosToLinuxName(name)
	if err != nil {
		return fmt.Errorf("interface %s: %w", name, err)
	}
	return manager.SetLinuxVRFMaster(ctx, linuxName, vrfName)
}

func (p *VPPPlugin) interfaceInTable(ctx context.Context, name string, tableID uint32) bool {
	swIfIndex, ok := p.ifaceIndex[name]
	if !ok {
		return false
	}
	for _, isIPv6 := range []bool{false, true} {
		current, err := p.client.GetInterfaceTable(ctx, swIfIndex, isIPv6)
		if err != nil || current != tableID {
			return false
		}
	}
	return true
}

func planByTable(plans map[string]routingInstancePlan, tableID uint32) (routingInstancePlan, bool) {
	if tableID == 0 {
		return routingInstancePlan{}, false
	}
	for _, plan := range plans {
		if plan.tableID == tableID {
			return plan, true
		}
	}
	return routingInstancePlan{}, false
}

func routingInstancePlanMap(instances map[string]*model.RoutingInstance) (map[string]routingInstancePlan, error) {
	modelPlans, err := model.RoutingInstanceTablePlans(instances)
	if err != nil {
		return nil, err
	}
	result := make(map[string]routingInstancePlan, len(modelPlans))
	for name, plan := range modelPlans {
		result[name] = routingInstancePlan{
			name:       plan.Name,
			tableID:    plan.TableID,
			interfaces: append([]string(nil), plan.Interfaces...),
		}
	}
	return result, nil
}

func routingInterfaceBindings(plans map[string]routingInstancePlan) map[string]uint32 {
	bindings := make(map[string]uint32)
	for _, plan := range plans {
		for _, name := range plan.interfaces {
			bindings[name] = plan.tableID
		}
	}
	return bindings
}

type routingBindingChange struct {
	name     string
	oldTable uint32
	newTable uint32
}

func routingBindingChanges(oldBindings, newBindings map[string]uint32) []routingBindingChange {
	namesSet := make(map[string]bool)
	for name := range oldBindings {
		namesSet[name] = true
	}
	for name := range newBindings {
		namesSet[name] = true
	}
	names := make([]string, 0, len(namesSet))
	for name := range namesSet {
		names = append(names, name)
	}
	sort.Strings(names)

	changes := make([]routingBindingChange, 0, len(names))
	for _, name := range names {
		oldTable := oldBindings[name]
		newTable := newBindings[name]
		if oldTable != newTable {
			changes = append(changes, routingBindingChange{name: name, oldTable: oldTable, newTable: newTable})
		}
	}
	return changes
}

func routingTablesToCreate(oldPlans, newPlans map[string]routingInstancePlan) []routingInstancePlan {
	var plans []routingInstancePlan
	for name, newPlan := range newPlans {
		oldPlan, exists := oldPlans[name]
		if !exists || oldPlan.tableID != newPlan.tableID {
			plans = append(plans, newPlan)
		}
	}
	sort.Slice(plans, func(i, j int) bool { return plans[i].name < plans[j].name })
	return plans
}

func routingTablesToDelete(oldPlans, newPlans map[string]routingInstancePlan) []routingInstancePlan {
	var plans []routingInstancePlan
	for name, oldPlan := range oldPlans {
		newPlan, exists := newPlans[name]
		if !exists || newPlan.tableID != oldPlan.tableID {
			plans = append(plans, oldPlan)
		}
	}
	sort.Slice(plans, func(i, j int) bool { return plans[i].name < plans[j].name })
	return plans
}

func (p *VPPPlugin) addIPTablePair(ctx context.Context, plan routingInstancePlan) error {
	table4 := pkgvpp.IPTable{ID: plan.tableID, Name: plan.name}
	if err := p.client.AddIPTable(ctx, table4); err != nil {
		return fmt.Errorf("add IPv4 table: %w", err)
	}
	table6 := pkgvpp.IPTable{ID: plan.tableID, IsIPv6: true, Name: plan.name}
	if err := p.client.AddIPTable(ctx, table6); err != nil {
		_ = p.client.DeleteIPTable(ctx, table4)
		return fmt.Errorf("add IPv6 table: %w", err)
	}
	return nil
}

func (p *VPPPlugin) deleteIPTablePair(ctx context.Context, plan routingInstancePlan) error {
	table4 := pkgvpp.IPTable{ID: plan.tableID, Name: plan.name}
	table6 := pkgvpp.IPTable{ID: plan.tableID, IsIPv6: true, Name: plan.name}
	var firstErr error
	if err := p.client.DeleteIPTable(ctx, table6); err != nil {
		firstErr = fmt.Errorf("delete IPv6 table: %w", err)
	}
	if err := p.client.DeleteIPTable(ctx, table4); err != nil && firstErr == nil {
		firstErr = fmt.Errorf("delete IPv4 table: %w", err)
	}
	return firstErr
}

func (p *VPPPlugin) setInterfaceTablePair(ctx context.Context, name string, tableID uint32, rollbackTableID uint32) error {
	swIfIndex, ok := p.ifaceIndex[name]
	if !ok {
		return fmt.Errorf("interface %s not found in VPP", name)
	}
	if err := p.client.SetInterfaceTable(ctx, swIfIndex, tableID, false); err != nil {
		return fmt.Errorf("set IPv4 table: %w", err)
	}
	if err := p.client.SetInterfaceTable(ctx, swIfIndex, tableID, true); err != nil {
		_ = p.client.SetInterfaceTable(ctx, swIfIndex, rollbackTableID, false)
		return fmt.Errorf("set IPv6 table: %w", err)
	}
	return nil
}

func (p *VPPPlugin) removeConfiguredAddresses(ctx context.Context, cfg *model.RouterConfig, name string, rollback *[]func(context.Context) error) error {
	swIfIndex, ok := p.ifaceIndex[name]
	if !ok {
		return fmt.Errorf("interface %s not found in VPP", name)
	}
	addresses, err := configuredInterfaceAddresses(cfg, name)
	if err != nil {
		return err
	}
	// VPP refuses to move an interface with addresses to another table, so
	// also remove addresses that VPP has but cfg does not list (cfg is empty
	// when the persisted configuration is reapplied at startup).
	listed := make(map[string]bool, len(addresses))
	for _, address := range addresses {
		listed[address.String()] = true
	}
	for existing := range p.existingInterfaceAddresses(ctx, swIfIndex) {
		if listed[existing] {
			continue
		}
		if address, err := pkgvpp.ParseCIDRAddress(existing); err == nil {
			addresses = append(addresses, address)
		}
	}
	for _, address := range addresses {
		if err := p.client.DeleteInterfaceAddress(ctx, swIfIndex, address); err != nil {
			return err
		}
		if rollback != nil {
			addressCopy := cloneIPNet(address)
			*rollback = append(*rollback, func(ctx context.Context) error {
				return p.client.SetInterfaceAddress(ctx, swIfIndex, addressCopy)
			})
		}
	}
	return nil
}

func (p *VPPPlugin) addConfiguredAddresses(ctx context.Context, cfg *model.RouterConfig, name string, rollback *[]func(context.Context) error) error {
	swIfIndex, ok := p.ifaceIndex[name]
	if !ok {
		return fmt.Errorf("interface %s not found in VPP", name)
	}
	addresses, err := configuredInterfaceAddresses(cfg, name)
	if err != nil {
		return err
	}
	for _, address := range addresses {
		if err := p.client.SetInterfaceAddress(ctx, swIfIndex, address); err != nil {
			return err
		}
		if rollback != nil {
			addressCopy := cloneIPNet(address)
			*rollback = append(*rollback, func(ctx context.Context) error {
				return p.client.DeleteInterfaceAddress(ctx, swIfIndex, addressCopy)
			})
		}
	}
	return nil
}

func configuredInterfaceAddresses(cfg *model.RouterConfig, name string) ([]*net.IPNet, error) {
	if cfg == nil || cfg.Interfaces == nil {
		return nil, nil
	}
	iface := cfg.Interfaces[name]
	if iface == nil {
		return nil, nil
	}

	type addressEntry struct {
		unit    int
		family  string
		address string
	}
	var entries []addressEntry
	for unitNum, unit := range iface.Units {
		if unit == nil {
			continue
		}
		for familyName, family := range unit.Family {
			if family == nil {
				continue
			}
			for _, address := range family.Addresses {
				entries = append(entries, addressEntry{unit: unitNum, family: familyName, address: address})
			}
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].unit != entries[j].unit {
			return entries[i].unit < entries[j].unit
		}
		if entries[i].family != entries[j].family {
			return entries[i].family < entries[j].family
		}
		return entries[i].address < entries[j].address
	})

	addresses := make([]*net.IPNet, 0, len(entries))
	for _, entry := range entries {
		ipNet, err := pkgvpp.ParseCIDRAddress(entry.address)
		if err != nil {
			return nil, fmt.Errorf("parse CIDR %s: %w", entry.address, err)
		}
		addresses = append(addresses, ipNet)
	}
	return addresses, nil
}

func mplsAddedInterfaces(oldMPLS, newMPLS *model.MPLSConfig) []string {
	return mplsDeltaInterfaces(oldMPLS, newMPLS)
}

func mplsRemovedInterfaces(oldMPLS, newMPLS *model.MPLSConfig) []string {
	return mplsDeltaInterfaces(newMPLS, oldMPLS)
}

func mplsDeltaInterfaces(fromMPLS, toMPLS *model.MPLSConfig) []string {
	fromSet := mplsInterfaceSet(fromMPLS)
	toSet := mplsInterfaceSet(toMPLS)
	var names []string
	for name := range toSet {
		if !fromSet[name] {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func mplsInterfaceSet(cfg *model.MPLSConfig) map[string]bool {
	set := make(map[string]bool)
	if cfg == nil {
		return set
	}
	for _, name := range cfg.Interfaces {
		if name != "" {
			set[name] = true
		}
	}
	return set
}

func (p *VPPPlugin) deleteLCPIfPresent(ctx context.Context, swIfIndex uint32) error {
	if _, err := p.lcpManager.Get(ctx, swIfIndex); err != nil {
		if isLCPNotFound(err) {
			return nil
		}
		return err
	}
	if err := p.lcpManager.Delete(ctx, swIfIndex); err != nil {
		if isLCPNotFound(err) {
			return nil
		}
		return err
	}
	return nil
}

func isLCPNotFound(err error) bool {
	return err != nil && strings.Contains(err.Error(), "LCP pair not found")
}

func (p *VPPPlugin) applyAddresses(ctx context.Context, swIfIndex uint32, ifaceCfg *model.InterfaceConfig, rollback *[]func(context.Context) error) error {
	existing := p.existingInterfaceAddresses(ctx, swIfIndex)
	for _, unit := range ifaceCfg.Units {
		for _, family := range unit.Family {
			for _, addrStr := range family.Addresses {
				ipNet, err := pkgvpp.ParseCIDRAddress(addrStr)
				if err != nil {
					return fmt.Errorf("parse CIDR %s: %w", addrStr, err)
				}
				if existing[ipNet.String()] {
					continue
				}
				if err := p.client.SetInterfaceAddress(ctx, swIfIndex, ipNet); err != nil {
					return fmt.Errorf("set address %s: %w", addrStr, err)
				}
				addrCopy := cloneIPNet(ipNet)
				*rollback = append(*rollback, func(ctx context.Context) error {
					return p.client.DeleteInterfaceAddress(ctx, swIfIndex, addrCopy)
				})
			}
		}
	}
	return nil
}

// existingInterfaceAddresses returns the addresses VPP already has on an
// interface, keyed by CIDR, so a startup reconcile does not add them twice.
func (p *VPPPlugin) existingInterfaceAddresses(ctx context.Context, swIfIndex uint32) map[string]bool {
	existing := make(map[string]bool)
	ifaces, err := p.client.ListInterfaces(ctx)
	if err != nil {
		return existing
	}
	for _, iface := range ifaces {
		if iface.SwIfIndex != swIfIndex {
			continue
		}
		for _, addr := range iface.Addresses {
			existing[addr.String()] = true
		}
	}
	return existing
}

func (p *VPPPlugin) deleteConfiguredAddresses(ctx context.Context, swIfIndex uint32, ifaceCfg *model.InterfaceConfig) error {
	if ifaceCfg == nil {
		return nil
	}
	var rollbackErr error
	for _, unit := range ifaceCfg.Units {
		if unit == nil {
			continue
		}
		for _, family := range unit.Family {
			if family == nil {
				continue
			}
			for _, addrStr := range family.Addresses {
				ipNet, err := pkgvpp.ParseCIDRAddress(addrStr)
				if err != nil {
					continue
				}
				if err := p.client.DeleteInterfaceAddress(ctx, swIfIndex, ipNet); err != nil {
					p.log.Warn("Failed to remove address during rollback",
						slog.Uint64("sw_if_index", uint64(swIfIndex)),
						slog.String("address", addrStr),
						slog.Any("error", err))
					rollbackErr = errors.Join(rollbackErr, fmt.Errorf("delete address %s: %w", addrStr, err))
				}
			}
		}
	}
	return rollbackErr
}

func cloneIPNet(ipNet *net.IPNet) *net.IPNet {
	if ipNet == nil {
		return nil
	}
	return &net.IPNet{
		IP:   append(net.IP(nil), ipNet.IP...),
		Mask: append(net.IPMask(nil), ipNet.Mask...),
	}
}

func (p *VPPPlugin) findJunosName(swIfIndex uint32) string {
	for name, idx := range p.ifaceIndex {
		if idx == swIfIndex {
			return name
		}
	}
	return ""
}

func (p *VPPPlugin) executeRollback(ctx context.Context, ops []func(context.Context) error) error {
	var rollbackErr error
	for i := len(ops) - 1; i >= 0; i-- {
		if err := ops[i](ctx); err != nil {
			p.log.Error("Rollback operation failed", slog.Any("error", err))
			rollbackErr = errors.Join(rollbackErr, err)
		}
	}
	return rollbackErr
}

func (p *VPPPlugin) rollbackApplyError(ctx context.Context, operationErr error, rollbackOps []func(context.Context) error) error {
	// A caller can time out during LACP convergence. The undo still needs
	// a live context to reattach the member and remove staged VLANs.
	undoCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if p.replayAccess != nil {
		if err := p.checkProcess(undoCtx); err != nil {
			return errors.Join(operationErr, fmt.Errorf("skip replay rollback on unverified VPP: %w", err))
		}
	}
	rollbackErr := p.executeRollback(undoCtx, rollbackOps)
	if rollbackErr == nil {
		p.applyFailureRolledBack = true
	}
	return withRollbackError(operationErr, rollbackErr)
}

func withRollbackError(operationErr, rollbackErr error) error {
	if rollbackErr == nil {
		return operationErr
	}
	return errors.Join(operationErr, fmt.Errorf("rollback failed: %w", rollbackErr))
}

func (p *VPPPlugin) updateLCPReconciliation(ctx context.Context) {
	status := p.checkLCPReconciliation(ctx)
	p.mu.Lock()
	p.lcpReconciliation = status
	p.mu.Unlock()
	p.logLCPReconciliation(status)
}

func (p *VPPPlugin) updateLCPReconciliationLocked(ctx context.Context) {
	status := p.checkLCPReconciliation(ctx)
	p.lcpReconciliation = status
	p.logLCPReconciliation(status)
}

func (p *VPPPlugin) updateQoSCapabilities(ctx context.Context) {
	status := QoSCapabilityStatus{LastCheck: time.Now()}
	capabilities, err := p.client.GetQoSCapabilities(ctx)
	if err != nil {
		status.LastError = vppQoSCapabilityErrorMessage
		p.log.Warn("VPP QoS capability detection failed", slog.String("error", status.LastError))
	} else {
		status.Capabilities = capabilities
		status.Capabilities.Diagnostics = append([]string(nil), capabilities.Diagnostics...)
	}

	p.mu.Lock()
	p.qosCapabilities = status
	p.mu.Unlock()
}

func (p *VPPPlugin) checkLCPReconciliation(ctx context.Context) LCPReconciliationStatus {
	status := LCPReconciliationStatus{
		LastRun:   time.Now(),
		PairCount: len(p.lcpManager.List()),
	}
	inconsistencies, err := p.lcpManager.CheckConsistency(ctx)
	if err != nil {
		status.LastError = vppLCPReconciliationErrorMessage
		return status
	}
	status.Inconsistencies = append([]string(nil), inconsistencies...)
	return status
}

func (p *VPPPlugin) logLCPReconciliation(status LCPReconciliationStatus) {
	if status.LastError != "" {
		p.log.Warn("LCP reconciliation check failed", slog.String("error", status.LastError))
		return
	}
	if len(status.Inconsistencies) > 0 {
		p.log.Warn("LCP reconciliation found inconsistencies",
			slog.Int("pairs", status.PairCount),
			slog.Int("inconsistencies", len(status.Inconsistencies)))
		return
	}
	p.log.Info("LCP reconciliation complete", slog.Int("pairs", status.PairCount))
}

func cloneLCPReconciliationStatus(status LCPReconciliationStatus) LCPReconciliationStatus {
	status.Inconsistencies = append([]string(nil), status.Inconsistencies...)
	return status
}

func cloneQoSCapabilityStatus(status QoSCapabilityStatus) QoSCapabilityStatus {
	status.Capabilities.Diagnostics = append([]string(nil), status.Capabilities.Diagnostics...)
	return status
}

// GetInterfaceIndex returns the VPP sw_if_index for a Junos interface name.
func (p *VPPPlugin) GetInterfaceIndex(name string) (uint32, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	idx, ok := p.ifaceIndex[name]
	return idx, ok
}
