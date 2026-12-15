package vpp

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/frr"
)

type processProbe interface {
	ProcessID(context.Context) (uint32, error)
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
		if client, ok := p.client.(interface{ APISocketPath() string }); ok && eng != nil {
			watch.path = client.APISocketPath()
			watch.replaced()
			probe := time.NewTicker(100 * time.Millisecond)
			defer probe.Stop()
			fast = probe.C
		}
		retries := 0
		replaced := false
		for {
			err := p.reconcileProcess(ctx, eng, replaced)
			replaced = false
			if err != nil {
				if ctx.Err() == nil {
					p.log.Warn("VPP unavailable; retrying recovery", "error", err)
				}
			} else {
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
					break wait
				case <-fast:
					if watch.replaced() {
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
		if err := p.client.Close(); err != nil {
			return err
		}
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
		return p.replayVPP(ctx, cfg, pid)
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
	p.log.Info("VPP configuration restored", "old_pid", p.vppPID, "pid", pid, "vnis", len(p.evpnSync),
		"pid_to_restore_ms", time.Since(p.recoveryStarted).Seconds()*1000)
	p.recoveryPID = 0
	p.vppPID = pid
	p.restoreCounters()
	p.checkpointCounters(ctx)
	return nil
}
