package vpp

import (
	"context"
	"encoding/binary"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"time"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/frr"
)

type processProbe interface {
	ProcessID(context.Context) (uint32, error)
}

// RecoveryStatus records events since plugin creation. LastPIDToRestore
// starts at the first observation of the replacement PID, including retries.
type RecoveryStatus struct {
	ProcessExits     uint64
	APITimeouts      uint64
	ReplayFailures   uint64
	ReplaySuccesses  uint64
	LastPIDToRestore time.Duration
	LastRestore      time.Time
}

// RecoveryStatus reads a coherent snapshot without acquiring the apply lock
// or contacting VPP. Never hold recoveryMu across I/O or while acquiring mu.
func (p *VPPPlugin) RecoveryStatus() RecoveryStatus {
	p.recoveryMu.Lock()
	defer p.recoveryMu.Unlock()
	return p.recoveryStatus
}

// SetRecoveryNeighbors configures optional default-table targets before Init.
func (p *VPPPlugin) SetRecoveryNeighbors(targets []netip.Addr) {
	p.recoveryNeighbors = slices.Clone(targets)
}

func connectedNeighbor(cfg *model.RouterConfig, target netip.Addr) bool {
	if cfg == nil || !target.IsGlobalUnicast() || target.Is4In6() || target.Zone() != "" {
		return false
	}
	connected := false
	for name, iface := range cfg.Interfaces {
		if iface == nil || iface.Units[0] == nil || iface.Units[0].VLANID != 0 {
			continue
		}
		for _, family := range iface.Units[0].Family {
			if family == nil {
				continue
			}
			for _, raw := range family.Addresses {
				prefix, err := netip.ParsePrefix(raw)
				if err != nil || !prefix.Contains(target) {
					continue
				}
				if target == prefix.Addr() {
					return false
				}
				if target.Is4() && prefix.Bits() < 31 {
					// Neither the subnet address nor directed broadcast is a peer.
					octets := target.As4()
					mask := ^uint32(0) >> prefix.Bits()
					host := binary.BigEndian.Uint32(octets[:]) & mask
					if host == 0 || host == mask {
						return false
					}
				}
				for _, vrf := range cfg.RoutingInstances {
					if vrf != nil && (slices.Contains(vrf.Interfaces, name) || slices.Contains(vrf.Interfaces, name+".0")) {
						return false
					}
				}
				connected = true
			}
		}
	}
	return connected
}

func (p *VPPPlugin) warmNeighbors(ctx context.Context, cfg *model.RouterConfig) {
	probe, ok := p.client.(interface {
		ProbeNeighbor(context.Context, netip.Addr) error
	})
	if !ok || len(p.recoveryNeighbors) == 0 {
		return
	}
	// Submit a single asynchronous ping per configured neighbor. Neither
	// the peer's response nor the optional ping plugin gates recovery.
	ctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	for _, target := range p.recoveryNeighbors {
		if !connectedNeighbor(cfg, target) {
			p.log.Warn("Skipping non-local recovery neighbor", "target", target)
			continue
		}
		if err := probe.ProbeNeighbor(ctx, target); err != nil {
			p.log.Warn("VPP neighbor probe failed", "target", target, "error", err)
		}
	}
}

// A new socket is a hint, never authority to replay configuration. Keep
// the PID check and the slower reconciliation loop as the source of truth.
type apiSocketWatch struct {
	path string
	last os.FileInfo
}

func (w *apiSocketWatch) replaced() bool {
	info, err := os.Stat(w.path)
	if err != nil || info.Mode()&os.ModeSocket == 0 {
		return false
	}
	old := w.last
	w.last = info
	return old == nil || !os.SameFile(old, info) || old.ModTime() != info.ModTime()
}

// StartReconciliation monitors VPP independently of dynamic EVPN configuration.
func (p *VPPPlugin) StartReconciliation(parent context.Context, eng *engine.Engine) {
	p.startReconciliation(parent, eng, frr.ReadEVPNState)
}

// A stopped or stuck VPP can keep both its PID and API socket. Probe the
// API independently of the slow reconciliation work. A timeout is diagnostic
// only: reconnect and replay remain serialized with configuration changes.
func (p *VPPPlugin) monitorAPI(ctx context.Context) {
	tick := time.NewTicker(40 * time.Millisecond)
	defer tick.Stop()
	var stalled uint32
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if !p.mu.TryRLock() {
			continue
		}
		pid := p.vppPID
		probe, cancel := context.WithTimeout(ctx, 35*time.Millisecond)
		observed, err := p.probeProcess(probe)
		timedOut := probe.Err() == context.DeadlineExceeded
		cancel()
		p.mu.RUnlock()
		if ctx.Err() != nil {
			return
		}
		if pid != stalled {
			stalled = 0
		}
		if err != nil && timedOut && stalled == 0 {
			p.recoveryMu.Lock()
			p.recoveryStatus.APITimeouts++
			p.recoveryMu.Unlock()
			p.log.Warn("VPP API response timeout", "pid", pid, "timeout_ms", 35)
			stalled = pid
		} else if stalled != 0 && err == nil && observed == stalled {
			p.log.Info("VPP API responsive again", "pid", pid)
			stalled = 0
		}
	}
}

func (p *VPPPlugin) startReconciliation(parent context.Context, eng *engine.Engine, read evpnReader) {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	p.stopReconciliation = func() {
		cancel()
		<-done
	}
	go func() {
		defer close(done)
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()
		var watch apiSocketWatch
		var fast <-chan time.Time
		var exitTick <-chan time.Time
		var watched uint32
		var exited func() bool
		var release func()
		defer func() {
			if release != nil {
				release()
			}
		}()
		if client, ok := p.client.(interface{ APISocketPath() string }); ok && eng != nil {
			monitorDone := make(chan struct{})
			go func() {
				defer close(monitorDone)
				p.monitorAPI(ctx)
			}()
			defer func() { <-monitorDone }()
			watch.path = client.APISocketPath()
			watch.replaced()
			probe := time.NewTicker(100 * time.Millisecond)
			defer probe.Stop()
			fast = probe.C
			exitProbe := time.NewTicker(25 * time.Millisecond)
			defer exitProbe.Stop()
			exitTick = exitProbe.C
		}
		armExitWatch := func() {
			if fast != nil {
				p.mu.RLock()
				pid := p.vppPID
				p.mu.RUnlock()
				if pid != watched {
					if release != nil {
						release()
					}
					watched = pid
					var err error
					exited, release, err = watchVPPExit(pid)
					if err != nil {
						p.log.Debug("VPP exit watch unavailable; using socket checks", "error", err)
					}
				}
			}
		}
		armExitWatch()
		retries := 0
		replaced := false
		waitingForSocket := false
		for {
			err := p.reconcileProcess(ctx, eng, replaced)
			replaced = false
			if err != nil {
				if ctx.Err() == nil {
					p.log.Warn("VPP unavailable; retrying recovery", "error", err)
				}
			} else {
				armExitWatch()
				waitingForSocket = false
				retries = 0
				p.syncEVPN(ctx, read)
				if err := p.syncVPN(ctx, eng); err != nil && ctx.Err() == nil {
					p.log.Warn("VPN reconciliation failed", "error", err)
				}
				if err := p.syncFlowSpec(ctx, eng, frr.ReadFlowSpec); err != nil && ctx.Err() == nil {
					p.log.Warn("FlowSpec reconciliation failed", "error", err)
				}
				p.mu.Lock()
				p.checkpointCounters(ctx)
				p.mu.Unlock()
			}
		wait:
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					// After a local exit, dialing the dead listener can hold
					// the engine lock through several seconds of backoff.
					// Keep a fallback for an already reconnected API even
					// if the socket metadata did not change.
					if waitingForSocket {
						p.mu.RLock()
						probe, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
						pid, _ := p.probeProcess(probe)
						cancel()
						p.mu.RUnlock()
						if pid == 0 {
							continue
						}
						waitingForSocket = false
					}
					break wait
				case <-exitTick:
					if exited != nil && exited() {
						p.recoveryMu.Lock()
						p.recoveryStatus.ProcessExits++
						p.recoveryMu.Unlock()
						p.log.Warn("VPP process exit detected", "pid", watched)
						release()
						exited, release = nil, nil
						// A fast socket tick may have already observed the
						// replacement and scheduled a failed replay retry.
						waitingForSocket = retries == 0
					}
					// Only accelerate socket checks after a confirmed exit.
					// Reconnect still requires a live API and a verified PID.
					if waitingForSocket && watch.replaced() {
						waitingForSocket = false
						replaced, retries = true, 3
						break wait
					}
				case <-fast:
					if watch.replaced() {
						waitingForSocket = false
						replaced = true
						// Interfaces may not exist yet when VPP binds the socket.
						retries = 3
						break wait
					}
					if retries > 0 {
						retries--
						break wait
					}
				}
			}
		}
	}()
}

// Caller holds p.mu. Never use cached sw_if_index values on a new process.
func (p *VPPPlugin) checkProcess(ctx context.Context) error {
	_, err := p.probeProcess(ctx)
	return err
}

func (p *VPPPlugin) probeProcess(ctx context.Context) (uint32, error) {
	if p.vppPID == 0 {
		return 0, nil
	}
	pid, err := p.client.(processProbe).ProcessID(ctx)
	if err != nil {
		return 0, err
	}
	if pid != p.vppPID {
		return pid, fmt.Errorf("VPP process changed from %d to %d", p.vppPID, pid)
	}
	return pid, nil
}

func (p *VPPPlugin) ensureProcess(ctx context.Context, eng *engine.Engine) error {
	return p.reconcileProcess(ctx, eng, false)
}

func (p *VPPPlugin) reconcileProcess(ctx context.Context, eng *engine.Engine, replaced bool) error {
	start := time.Now()
	p.mu.RLock()
	// Bound only the potentially stale channel, never reconnect or replay.
	probe := ctx
	if replaced {
		var cancel context.CancelFunc
		probe, cancel = context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
	}
	observed, err := p.probeProcess(probe)
	observedAt := time.Now()
	p.mu.RUnlock()
	if err == nil || ctx.Err() != nil || eng == nil {
		return err
	}
	// Use the same lock order as commits. A failed FRR apply may still
	// roll back the last VPP changes before we get the running snapshot.
	return eng.WithRunningConfig(func(cfg *model.RouterConfig) error {
		p.mu.Lock()
		defer p.mu.Unlock()
		if err := ctx.Err(); err != nil {
			return err
		}
		if observed != 0 && observed != p.vppPID && observed != p.recoveryPID {
			p.recoveryPID, p.recoveryStarted = observed, observedAt
		}
		locked := time.Now()
		if err := p.client.Close(); err != nil {
			return err
		}
		closed := time.Now()
		connect, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := p.client.Connect(connect); err != nil {
			return fmt.Errorf("reconnect VPP: %w", err)
		}
		pid, err := p.client.(processProbe).ProcessID(ctx)
		if err != nil {
			return err
		}
		if pid == p.vppPID {
			p.recoveryPID = 0
			p.log.Info("VPP API connection restored", "pid", pid)
			return nil
		}
		// Keep the first observation across failed attempts for this PID.
		if pid != p.recoveryPID {
			p.recoveryPID, p.recoveryStarted = pid, time.Now()
		}
		p.log.Info("VPP replacement verified", "pid", pid, "socket_changed", replaced,
			"probe_ms", observedAt.Sub(start).Milliseconds(), "lock_ms", locked.Sub(observedAt).Milliseconds(),
			"close_ms", closed.Sub(locked).Milliseconds(), "connect_ms", time.Since(closed).Milliseconds())
		if err := p.replayVPP(ctx, cfg, pid); err != nil {
			p.recoveryMu.Lock()
			p.recoveryStatus.ReplayFailures++
			p.recoveryMu.Unlock()
			return err
		}
		return nil
	})
}

// replayVPP stages a fresh plugin against the replacement process. Only
// publish its caches after the entire VPP apply succeeds. A failed replay
// leaves the old PID in place so the worker retries rather than syncing
// against a partially initialized dataplane.
func (p *VPPPlugin) replayVPP(ctx context.Context, cfg *model.RouterConfig, pid uint32) error {
	next := NewVPPPlugin(p.client, p.hwConfig, nil)
	next.log = p.log
	next.vppPID = pid
	next.segmentPath = p.segmentPath
	next.evpnCommand = p.evpnCommand
	next.replayAccess = make(map[int]*evpnAccess)
	for id, v := range p.evpnSync {
		if v.access != nil {
			next.replayAccess[id] = v.access
		}
	}
	if err := next.discoverInterfaces(ctx); err != nil {
		return fmt.Errorf("rediscover VPP interfaces: %w", err)
	}
	if err := next.ApplyChanges(ctx, engine.ComputeDiff(nil, cfg)); err != nil {
		return fmt.Errorf("replay running configuration on VPP %d: %w", pid, err)
	}
	p.lcpManager = next.lcpManager
	p.lcpReconciliation = next.lcpReconciliation
	p.qosCapabilities = next.qosCapabilities
	p.ifaceIndex = next.ifaceIndex
	p.filters, p.bonds, p.etherUndo = next.filters, next.bonds, nil
	p.flow = next.flow
	p.vpn = next.vpn
	p.vpnSaved = vpnFIB{}
	p.vxlanIfIndex = next.vxlanIfIndex
	p.appliedAddrs = next.appliedAddrs
	p.removedInterfaces = next.removedInterfaces
	p.applyFailureRolledBack = false
	p.evpnSync = next.evpnSync
	restored := time.Now()
	elapsed := restored.Sub(p.recoveryStarted)
	p.recoveryMu.Lock()
	p.recoveryStatus.ReplaySuccesses++
	p.recoveryStatus.LastRestore = restored
	p.recoveryStatus.LastPIDToRestore = elapsed
	p.recoveryMu.Unlock()
	p.log.Info("VPP configuration restored", "old_pid", p.vppPID, "pid", pid, "vnis", len(p.evpnSync),
		"pid_to_restore_ms", elapsed.Seconds()*1000)
	p.recoveryPID = 0
	p.vppPID = pid
	p.warmNeighbors(ctx, cfg)
	p.restoreCounters()
	p.checkpointCounters(ctx)
	return nil
}
