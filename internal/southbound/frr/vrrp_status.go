package frr

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"

	pkgfrr "github.com/akam1o/arca-router/pkg/frr"
)

const (
	defaultVRRPStatusInterval     = 5 * time.Second
	fastVRRPStatusInterval        = 500 * time.Millisecond
	frrVRRPStatusReadErrorMessage = "read FRR VRRP status failed"
)

// VRRPOperationalStatus is the latest FRR VRRP runtime state observed by arca-routerd.
type VRRPOperationalStatus struct {
	Transitions      VRRPTransitions
	LastRun          time.Time
	ConfiguredGroups int
	ObservedGroups   int
	ActiveGroups     int
	Groups           []VRRPGroupOperationalStatus
	Issues           []string
	LastError        string
}

// VRRPTransitions aggregates observed role changes across local groups.
// Times refer to FRR samples, not the forwarding cutover.
type VRRPTransitions struct {
	ToMaster   uint64
	ToBackup   uint64
	LastMaster time.Time
	LastBackup time.Time
}

// publishVRRPLocked is shared by health checks and the periodic sampler.
// Apply and rollback establish a new baseline but retain process totals.
func (p *FRRPlugin) publishVRRPLocked(next VRRPOperationalStatus, reset bool) {
	prev := p.vrrpStatus
	next.Transitions = prev.Transitions
	if !reset && prev.LastError == "" && next.LastError == "" {
		// fillVRRPConvergenceStatus emits one row per configured group in
		// configuration order, including missing groups. The configuration
		// is immutable between resets, so each slot also identifies the AF.
		for i, group := range next.Groups {
			if i >= len(prev.Groups) || !group.Active || !prev.Groups[i].Active {
				continue
			}
			before := strings.TrimSpace(prev.Groups[i].State)
			after := strings.TrimSpace(group.State)
			switch {
			case strings.EqualFold(before, "backup") && strings.EqualFold(after, "master"):
				next.Transitions.ToMaster++
				next.Transitions.LastMaster = next.LastRun
			case strings.EqualFold(before, "master") && strings.EqualFold(after, "backup"):
				next.Transitions.ToBackup++
				next.Transitions.LastBackup = next.LastRun
			}
		}
	}
	p.vrrpStatus = next
}

// VRRPGroupOperationalStatus is the observed state for one configured VRRP group.
type VRRPGroupOperationalStatus struct {
	Interface      string
	ID             int
	VirtualAddress string
	State          string
	Observed       bool
	Active         bool
}

func (p *FRRPlugin) runVRRPStatusLoop(ctx context.Context) {
	ticker := time.NewTicker(fastVRRPStatusInterval)
	defer ticker.Stop()
	const regularTicks = int(defaultVRRPStatusInterval / fastVRRPStatusInterval)
	ticks := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			ticks = (ticks + 1) % regularTicks
			p.refreshVRRPStatus(ctx, ticks == 0)
		}
	}
}

func fastVRRPStatus(cfg *pkgfrr.Config) bool {
	if cfg != nil && cfg.VRRP != nil {
		for _, group := range cfg.VRRP.Groups {
			if ms := group.AdvertisementIntervalMS; ms > 0 && ms < 1000 {
				return true
			}
		}
	}
	return false
}

func (p *FRRPlugin) refreshVRRPStatus(ctx context.Context, regular bool) {
	p.mu.Lock()
	cfg := p.currentFRRConfig
	p.mu.Unlock()
	if !regular && !fastVRRPStatus(cfg) {
		return
	}
	status := p.checkVRRPOperationalStatus(ctx, cfg)
	p.mu.Lock()
	// A commit, rollback or health check can finish during the vtysh read.
	if cfg != p.currentFRRConfig || status.LastRun.Before(p.vrrpStatus.LastRun) {
		p.mu.Unlock()
		return
	}
	p.publishVRRPLocked(status, false)
	p.mu.Unlock()
	if regular {
		p.logVRRPStatus(status)
	}
}

func (p *FRRPlugin) checkVRRPOperationalStatus(ctx context.Context, cfg *pkgfrr.Config) VRRPOperationalStatus {
	status := VRRPOperationalStatus{
		LastRun:          time.Now(),
		ConfiguredGroups: configuredVRRPGroupCount(cfg),
	}
	if status.ConfiguredGroups == 0 {
		return status
	}
	if p.statusReader == nil {
		status.LastError = "FRR VRRP status reader is unavailable"
		status.Issues = []string{status.LastError}
		return status
	}
	observed, err := p.statusReader.ReadVRRPStatus(ctx)
	if err != nil {
		status.LastError = frrVRRPStatusReadErrorMessage
		status.Issues = []string{frrVRRPStatusReadErrorMessage}
		return status
	}
	fillVRRPConvergenceStatus(&status, cfg, observed)
	return status
}

func fillVRRPConvergenceStatus(status *VRRPOperationalStatus, cfg *pkgfrr.Config, observed *pkgfrr.VRRPStatus) {
	if status == nil || cfg == nil || cfg.VRRP == nil {
		return
	}
	observedByKey := make(map[string]pkgfrr.VRRPRouterStatus)
	if observed != nil {
		for _, group := range observed.Groups {
			if group.Interface == "" || group.VRID == 0 {
				continue
			}
			observedByKey[vrrpOperationalKey(group.Interface, group.VRID)] = group
		}
	}

	for _, expected := range cfg.VRRP.Groups {
		groupStatus := VRRPGroupOperationalStatus{
			Interface:      expected.Interface,
			ID:             expected.ID,
			VirtualAddress: expected.VirtualAddress,
			State:          "missing",
		}
		key := vrrpOperationalKey(expected.Interface, expected.ID)
		group, ok := observedByKey[key]
		if !ok {
			status.Groups = append(status.Groups, groupStatus)
			status.Issues = append(status.Issues,
				fmt.Sprintf("FRR VRRP group %d on %s is missing", expected.ID, expected.Interface))
			continue
		}
		status.ObservedGroups++
		state := observedStateForExpectedFamily(group, expected.VirtualAddress)
		if isActiveVRRPState(state) {
			groupStatus.Observed = true
			groupStatus.Active = true
			groupStatus.State = state
			status.Groups = append(status.Groups, groupStatus)
			status.ActiveGroups++
			continue
		}
		groupStatus.Observed = true
		if state == "" {
			state = "unknown"
		}
		groupStatus.State = state
		status.Groups = append(status.Groups, groupStatus)
		status.Issues = append(status.Issues,
			fmt.Sprintf("FRR VRRP group %d on %s is not active: %s", expected.ID, expected.Interface, state))
	}
}

func configuredVRRPGroupCount(cfg *pkgfrr.Config) int {
	if cfg == nil || cfg.VRRP == nil {
		return 0
	}
	return len(cfg.VRRP.Groups)
}

func observedStateForExpectedFamily(status pkgfrr.VRRPRouterStatus, virtualAddress string) string {
	ip := net.ParseIP(virtualAddress)
	if ip != nil && ip.To4() == nil {
		if status.IPv6State != "" {
			return status.IPv6State
		}
		return status.State
	}
	if status.IPv4State != "" {
		return status.IPv4State
	}
	return status.State
}

func isActiveVRRPState(state string) bool {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "master", "backup":
		return true
	default:
		return false
	}
}

func vrrpOperationalKey(iface string, id int) string {
	return fmt.Sprintf("%s:%d", iface, id)
}

func (p *FRRPlugin) logVRRPStatus(status VRRPOperationalStatus) {
	if status.ConfiguredGroups == 0 {
		return
	}
	if status.LastError != "" {
		p.log.Warn("FRR VRRP status check failed", "error", status.LastError)
		return
	}
	if len(status.Issues) > 0 {
		p.log.Warn("FRR VRRP status found convergence issues",
			"configured_groups", status.ConfiguredGroups,
			"observed_groups", status.ObservedGroups,
			"active_groups", status.ActiveGroups,
			"issues", len(status.Issues))
		return
	}
	p.log.Info("FRR VRRP status converged",
		"configured_groups", status.ConfiguredGroups,
		"active_groups", status.ActiveGroups)
}

func cloneVRRPOperationalStatus(status VRRPOperationalStatus) VRRPOperationalStatus {
	status.Groups = append([]VRRPGroupOperationalStatus(nil), status.Groups...)
	status.Issues = append([]string(nil), status.Issues...)
	return status
}
