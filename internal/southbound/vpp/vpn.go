package vpp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"time"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/frr"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

type vpnBinding struct {
	tables  map[string]frr.VPNTable
	uplinks map[string]bool
	v4, v6  bool
}

func vpnBindingFor(c *model.RouterConfig) (vpnBinding, error) {
	var b vpnBinding
	if c == nil || c.Protocols == nil || c.Protocols.BGP == nil || c.Protocols.MPLS == nil {
		return b, nil
	}
	for _, group := range c.Protocols.BGP.Groups {
		if group != nil && len(group.Neighbors) != 0 {
			b.v4 = b.v4 || group.VPNv4
			b.v6 = b.v6 || group.VPNv6
		}
	}
	if !b.v4 && !b.v6 {
		return b, nil
	}
	b.uplinks = make(map[string]bool)
	for _, name := range c.Protocols.MPLS.Interfaces {
		host, err := pkgvpp.ConvertJunosToLinuxName(name)
		if err != nil {
			return b, err
		}
		b.uplinks[host] = true
	}
	b.tables = make(map[string]frr.VPNTable)
	for name, vrf := range c.RoutingInstances {
		if vrf == nil {
			continue
		}
		export := vrf.VRFTarget != "" || len(vrf.VRFTargetExport) != 0
		importVPN := vrf.VRFTarget != "" || len(vrf.VRFTargetImport) != 0
		if !export && !importVPN {
			continue
		}
		id, _, err := model.RoutingInstanceTableID(name, vrf)
		if err != nil {
			return b, err
		}
		b.tables[name] = frr.VPNTable{RD: vrf.RouteDistinguisher, ID: id, Export: export, Import: importVPN}
	}
	return b, nil
}

type vpnFIB struct {
	labels map[uint32]frr.VPNLabel
	paths  map[pkgvpp.VPNv6Route]bool
}

// Preserve only paths we programmed, so a withdrawal while arca-routerd
// is stopped can be reconciled without clearing unrelated VPP routes.
type vpnCheckpoint struct {
	PID    uint32
	Labels map[uint32]frr.VPNLabel
	Paths  []pkgvpp.VPNv6Route
}

func (p *VPPPlugin) EnableVPNCheckpoints(path string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.vpnPath = path
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var saved vpnCheckpoint
	if err := json.Unmarshal(raw, &saved); err != nil {
		return err
	}
	if p.vppPID != 0 && saved.PID == p.vppPID {
		p.vpn.labels = saved.Labels
		p.vpn.paths = make(map[pkgvpp.VPNv6Route]bool)
		for _, path := range saved.Paths {
			p.vpn.paths[path] = true
		}
		p.vpnSaved = p.vpn.clone()
	}
	return nil
}

func (s vpnFIB) clone() vpnFIB {
	return vpnFIB{labels: maps.Clone(s.labels), paths: maps.Clone(s.paths)}
}

func (p *VPPPlugin) checkpointVPN() error {
	if p.vpnPath == "" || (maps.Equal(p.vpnSaved.labels, p.vpn.labels) && maps.Equal(p.vpnSaved.paths, p.vpn.paths)) {
		return nil
	}
	saved := vpnCheckpoint{PID: p.vppPID, Labels: p.vpn.labels, Paths: slices.Collect(maps.Keys(p.vpn.paths))}
	if err := saveCheckpoint(p.vpnPath, saved); err != nil {
		return err
	}
	p.vpnSaved = p.vpn.clone()
	return nil
}

func (p *VPPPlugin) drainVPN(ctx context.Context, undo *[]func(context.Context) error) error {
	client, ok := p.client.(pkgvpp.VPNClient)
	if !ok {
		return fmt.Errorf("cannot withdraw VPN forwarding entries")
	}
	old := p.vpn.clone()
	*undo = append(*undo, func(ctx context.Context) error {
		return p.vpn.reconcile(ctx, client, old)
	})
	return p.vpn.reconcile(ctx, client, vpnFIB{})
}

// Remove stale paths before additions, especially when zebra reuses labels.
// Record each successful operation so a retry resumes after partial failure.
func (s *vpnFIB) reconcile(ctx context.Context, client pkgvpp.VPNClient, want vpnFIB) error {
	for path := range s.paths {
		if !want.paths[path] {
			if err := client.SetVPNv6Route(ctx, path, false); err != nil {
				return err
			}
			delete(s.paths, path)
		}
	}
	for label, old := range s.labels {
		if want.labels[label] != old {
			if err := client.SetVPNLabel(ctx, label, old.Table, old.IPv6, false); err != nil {
				return err
			}
			delete(s.labels, label)
		}
	}
	if s.labels == nil {
		s.labels = make(map[uint32]frr.VPNLabel)
	}
	if s.paths == nil {
		s.paths = make(map[pkgvpp.VPNv6Route]bool)
	}
	for label, next := range want.labels {
		if s.labels[label] != next {
			if err := client.SetVPNLabel(ctx, label, next.Table, next.IPv6, true); err != nil {
				return err
			}
			s.labels[label] = next
		}
	}
	for path := range want.paths {
		if !s.paths[path] {
			if err := client.SetVPNv6Route(ctx, path, true); err != nil {
				return err
			}
			s.paths[path] = true
		}
	}
	return nil
}

func (p *VPPPlugin) syncVPN(ctx context.Context, eng *engine.Engine) error {
	if eng == nil {
		return nil
	}
	snapshot := eng.RunningSnapshot()
	if snapshot == nil {
		return nil
	}
	b, err := vpnBindingFor(snapshot.Config)
	if err != nil {
		return err
	}
	p.mu.RLock()
	empty := len(p.vpn.labels)+len(p.vpn.paths)+len(p.vpnSaved.labels)+len(p.vpnSaved.paths) == 0
	p.mu.RUnlock()
	if len(b.tables) == 0 && empty {
		return nil
	}
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	state, err := frr.ReadVPNState(probe, b.tables, b.v4, b.v6)
	if err != nil {
		return err
	}
	return eng.WithRunningConfig(func(_ *model.RouterConfig) error {
		if now := eng.RunningSnapshot(); now == nil || now.Version != snapshot.Version || now.Hash != snapshot.Hash {
			return nil
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if err := p.checkProcess(ctx); err != nil {
			return err
		}
		client, ok := p.client.(pkgvpp.VPNClient)
		if !ok {
			return fmt.Errorf("VPP client does not support VPN forwarding")
		}
		want := vpnFIB{labels: state.Labels, paths: make(map[pkgvpp.VPNv6Route]bool)}
		if len(state.Paths) != 0 {
			pairs, err := p.client.ListLCPInterfaces(ctx)
			if err != nil {
				return err
			}
			for _, pair := range pairs {
				if !b.uplinks[pair.LinuxIfName] {
					continue
				}
				for _, path := range state.Paths {
					if path.Interface == pair.LinuxIfName {
						want.paths[pkgvpp.VPNv6Route{
							Table: path.Table, Interface: pair.VPPSwIfIndex, Prefix: path.Prefix,
							NextHop: path.NextHop, Transport: path.Transport, Service: path.Service,
						}] = true
					}
				}
			}
		}
		err = p.vpn.reconcile(ctx, client, want)
		return errors.Join(err, p.checkpointVPN())
	})
}
