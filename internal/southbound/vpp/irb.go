package vpp

import (
	"context"
	"fmt"
	"net/netip"

	"github.com/akam1o/arca-router/pkg/frr"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

type irbState struct {
	read      func(context.Context, int, netip.Addr, string, uint32, bool) (frr.L3VNIState, error)
	index     uint32
	mac       [6]byte
	neighbors map[netip.Addr][6]byte
	routes    map[netip.Prefix]map[netip.Addr]bool
}

type irbInspector interface {
	InspectIRB(context.Context, *pkgvpp.EVPNInventory, uint32, string, string, bool) (map[netip.Addr][6]byte, map[netip.Prefix]map[netip.Addr]bool, error)
}

func (p *VPPPlugin) resumeIRB(ctx context.Context, v *dynamicVNI, inv *pkgvpp.EVPNInventory) error {
	if inv.BVI == 0 && v.plan.gateway == "" && (v.irb == nil || len(inv.Tunnels) == 0) {
		return nil
	}
	inspect, ok := p.client.(irbInspector)
	if !ok || inv.BVI == 0 || inv.RouterMAC == [6]byte{} || (v.irb == nil && v.plan.gateway == "") ||
		((v.plan.managedL3 || v.plan.gateway != "") && inv.RouterMAC != v.bridgeMAC()) {
		return fmt.Errorf("unexpected BVI on VNI %d", v.plan.vni)
	}
	neighbors, routes, err := inspect.InspectIRB(ctx, inv, v.plan.routingTableID, v.plan.gateway, v.plan.gateway6, v.plan.dual)
	if err != nil {
		return err
	}
	if v.irb != nil {
		v.irb.index, v.irb.mac = inv.BVI, inv.RouterMAC
		v.irb.neighbors, v.irb.routes = neighbors, routes
	} else {
		v.access.bvi = inv.BVI
		v.access.address, err = pkgvpp.ParseCIDRAddress(v.plan.gateway)
		if err == nil && v.plan.dual {
			v.access.address6, err = pkgvpp.ParseCIDRAddress(v.plan.gateway6)
		}
	}
	return err
}

// syncIRB runs under the plugin lock. A symmetric L3 VNI carries Ethernet
// frames addressed to the egress router, not raw IP VXLAN payloads. Withdraw
// dependent paths first and record each completed step for the next poll.
func (p *VPPPlugin) syncIRB(ctx context.Context, v *dynamicVNI, want frr.L3VNIState) error {
	c, ok := p.client.(pkgvpp.IRBClient)
	if !ok {
		return fmt.Errorf("IRB operations unavailable")
	}
	s := v.irb
	if v.plan.managedL3 && want.RouterMAC != [6]byte{} && want.RouterMAC != v.bridgeMAC() {
		return fmt.Errorf("router MAC does not match managed L3 VNI %d", v.plan.vni)
	}
	table := v.plan.routingTableID
	for prefix, paths := range s.routes {
		for peer := range paths {
			if s.mac == want.RouterMAC && want.Routes[prefix][peer] && s.neighbors[peer] == want.Peers[peer] {
				continue
			}
			if err := c.SetIRBRoute(ctx, table, s.index, prefix, peer, false); err != nil {
				return fmt.Errorf("withdraw %s: %w", prefix, err)
			}
			delete(paths, peer)
		}
		if len(paths) == 0 {
			delete(s.routes, prefix)
		}
	}
	for peer, mac := range s.neighbors {
		if s.mac == want.RouterMAC && want.Peers[peer] == mac {
			continue
		}
		if err := c.SetIRBNeighbor(ctx, s.index, peer, mac, false); err != nil {
			return fmt.Errorf("remove IRB neighbor %s: %w", peer, err)
		}
		delete(s.neighbors, peer)
	}
	if s.index != 0 && s.mac != want.RouterMAC {
		if err := c.DeleteIRB(ctx, s.index, v.plan.bridgeID, v.plan.dual); err != nil {
			return fmt.Errorf("delete IRB: %w", err)
		}
		s.index, s.mac = 0, [6]byte{}
	}
	if s.index == 0 && want.RouterMAC != [6]byte{} {
		idx, err := c.CreateIRB(ctx, v.plan.bridgeID, table, want.RouterMAC, v.plan.dual)
		if err != nil {
			return fmt.Errorf("create tenant BVI: %w", err)
		}
		s.index, s.mac = idx, want.RouterMAC
	}
	fdb := frr.EVPNState{Peers: make(map[netip.Addr]bool), MACs: make(map[[6]byte]netip.Addr)}
	for peer, mac := range want.Peers {
		fdb.Peers[peer.Unmap()], fdb.MACs[mac] = true, peer.Unmap()
	}
	if err := p.reconcileEVPN(ctx, v, fdb); err != nil {
		return err
	}
	for peer, mac := range want.Peers {
		if s.neighbors[peer] == mac {
			continue
		}
		if err := c.SetIRBNeighbor(ctx, s.index, peer, mac, true); err != nil {
			return fmt.Errorf("install IRB neighbor %s: %w", peer, err)
		}
		s.neighbors[peer] = mac
	}
	for prefix, paths := range want.Routes {
		for peer := range paths {
			if s.routes[prefix][peer] {
				continue
			}
			if err := c.SetIRBRoute(ctx, table, s.index, prefix, peer, true); err != nil {
				return fmt.Errorf("install %s: %w", prefix, err)
			}
			if s.routes[prefix] == nil {
				s.routes[prefix] = make(map[netip.Addr]bool)
			}
			s.routes[prefix][peer] = true
		}
	}
	return nil
}
