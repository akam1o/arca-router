package vpp

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"slices"
	"time"

	"github.com/akam1o/arca-router/pkg/frr"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

type evpnInspector interface {
	InspectEVPN(context.Context, pkgvpp.BridgeDomain, netip.Addr, uint32) (*pkgvpp.EVPNInventory, error)
}

type dynamicVNI struct {
	aliases    map[[6]byte]bool
	df         bool
	subif      uint32
	irb        *irbState
	plan       evpnVXLANPlan
	local      netip.Addr
	tunnels    map[netip.Addr]*evpnTunnel
	macs       map[[6]byte]netip.Addr
	access     *evpnAccess
	tag        string
	resumed    bool
	duplicates map[[6]byte]bool
}

// Remember partial operations so an API error can be retried without
// recreating a tunnel or deleting a MAC that was already withdrawn.
type evpnTunnel struct {
	index    uint32
	attached bool
	up       bool
}

type evpnReader func(context.Context, int, netip.Addr) (frr.EVPNState, error)

func (p *VPPPlugin) syncEVPN(ctx context.Context, read evpnReader) {
	p.mu.RLock()
	if len(p.evpnSync) == 0 {
		p.mu.RUnlock()
		return
	}
	active := maps.Clone(p.evpnSync)
	p.mu.RUnlock()
	for id, v := range active {
		if ctx.Err() != nil {
			return
		}
		// Never hold the config lock while waiting on FRR. A commit may
		// replace this VNI even if it reuses the same numeric ID.
		query, cancel := context.WithTimeout(ctx, 2*time.Second)
		var state frr.EVPNState
		var segment frr.LocalSegment
		var routed frr.L3VNIState
		var err error
		if v.irb != nil {
			routed, err = v.irb.read(query, id, v.local, v.plan.routingInstance, v.plan.routingTableID, v.plan.dual)
		} else {
			if v.plan.mode == "all-active" {
				state, err = frr.ReadSegmentState(query, id, v.local, v.plan.esi)
			} else {
				state, err = read(query, id, v.local)
			}
			if err == nil && v.plan.esi != "" {
				segment, err = frr.ReadLocalSegment(query, id, v.plan.esi, v.plan.preference)
			}
		}
		cancel()
		if err == nil || v.plan.esi != "" {
			p.mu.Lock()
			if p.evpnSync[id] == v && ctx.Err() == nil {
				if processErr := p.checkProcess(ctx); processErr != nil {
					err = processErr
				} else {
					if v.irb != nil {
						err = p.syncIRB(ctx, v, routed)
					} else if v.plan.esi != "" {
						err = p.syncSegment(ctx, v, state, segment, err)
					} else {
						err = p.syncVNI(ctx, v, state)
					}
				}
			}
			p.mu.Unlock()
		}
		if err != nil && ctx.Err() == nil {
			p.log.Warn("EVPN sync failed; will retry", "vni", id, "error", err)
		}
	}
}

// Read the access FIB before applying FRR's snapshot: VPP may already have
// moved a provisioned tunnel entry onto the access port. Deleting it by
// the old tunnel index would fail and re-installing it would lose the move.
func (p *VPPPlugin) syncVNI(ctx context.Context, v *dynamicVNI, state frr.EVPNState) error {
	for mac := range state.Duplicates {
		if !v.duplicates[mac] {
			p.log.Warn("EVPN duplicate MAC suppressed", "vni", v.plan.vni, "mac", net.HardwareAddr(mac[:]).String())
		}
	}
	for mac := range v.duplicates {
		if !state.Duplicates[mac] {
			p.log.Info("EVPN duplicate MAC cleared", "vni", v.plan.vni, "mac", net.HardwareAddr(mac[:]).String())
		}
	}
	v.duplicates = state.Duplicates
	a := v.access
	if a == nil || !a.attached {
		return p.reconcileEVPN(ctx, v, state)
	}
	query, cancel := context.WithTimeout(ctx, 2*time.Second)
	learned, err := p.client.LearnedMACs(query, v.accessPort(), v.plan.bridgeID)
	// VPP can retain subinterface FDB entries after the parent goes down.
	// Flush only that circuit, never the whole bridge or remote tunnel MACs.
	if err == nil && v.subif != 0 && len(learned) > 0 {
		var parent *pkgvpp.Interface
		parent, err = p.client.GetInterface(query, v.plan.accessIndex)
		if err == nil && (!parent.AdminUp || !parent.LinkUp) {
			err = p.client.(pkgvpp.VLANClient).FlushAccessVLAN(query, v.subif)
			learned = nil
		}
	}
	cancel()
	if err != nil {
		return fmt.Errorf("read access MACs: %w", err)
	}
	var moves map[[6]byte]bool
	for mac := range learned {
		delete(v.macs, mac)
		if state.Duplicates[mac] {
			continue
		}
		if _, remote := state.MACs[mac]; !remote || a.advertised[mac] {
			// A remote winner for an already advertised local MAC is a
			// move away. Do not compete with zebra by advertising it again.
			continue
		}
		if moves == nil {
			moves = make(map[[6]byte]bool)
			state.MACs = maps.Clone(state.MACs)
		}
		moves[mac] = true
		delete(state.MACs, mac)
	}
	if err := p.syncAliases(ctx, v, state.Aliases, learned, false); err != nil {
		return err
	}
	err = p.reconcileEVPN(ctx, v, state)
	if err == nil {
		err = p.syncAliases(ctx, v, state.Aliases, learned, true)
	}
	localCtx, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	return errors.Join(err, p.syncLocalMACs(localCtx, v, learned, moves))
}

func (p *VPPPlugin) addDynamicVNI(ctx context.Context, plan evpnVXLANPlan, rollback *[]func(context.Context) error) error {
	bridge := evpnBridgeDomain(plan)
	if plan.access != "" {
		bridge.AgeMinutes = 5
	}
	v := &dynamicVNI{
		plan:    plan,
		local:   netip.AddrFrom4([4]byte(plan.request.SourceAddress.To4())),
		tunnels: make(map[netip.Addr]*evpnTunnel),
		macs:    make(map[[6]byte]netip.Addr),
	}
	key := fmt.Sprintf("%d/%s/%s/%s/%s", plan.vni, v.local, plan.sourceInterface, plan.access, plan.bridgeDomain)
	if plan.esi != "" {
		key += fmt.Sprintf("/es/%s/%s/%d", plan.esi, plan.mode, plan.preference)
	}
	if plan.vlan.Outer != 0 {
		key += fmt.Sprintf("/vlan/%d/%d", plan.vlan.Outer, plan.vlan.Inner)
	}
	if plan.gateway != "" || plan.managedL3 {
		key += fmt.Sprintf("/managed/%s/%d/%s", plan.routingInstance, plan.routingTableID, plan.gateway)
		if plan.dual {
			key += "/dual/" + plan.gateway6
		}
	}
	if plan.routingInstance != "" && plan.gateway == "" {
		key += fmt.Sprintf("/irb/%s/%d", plan.routingInstance, plan.routingTableID)
		v.irb = &irbState{read: frr.ReadL3VNI, neighbors: make(map[netip.Addr][6]byte), routes: make(map[netip.Prefix]map[netip.Addr]bool)}
		bridge.Flood, bridge.UUFlood, bridge.Learn = false, false, false
	}
	hash := sha256.Sum256([]byte(key))
	v.tag = fmt.Sprintf("arca-evpn:%x", hash[:16])
	bridge.Tag = v.tag
	if plan.vlan.Outer != 0 {
		client, ok := p.client.(pkgvpp.VLANClient)
		if !ok {
			return fmt.Errorf("VNI %d requires VLAN subinterface support", plan.vni)
		}
		idx, err := client.FindAccessVLAN(ctx, plan.vlan, v.tag)
		if err != nil {
			return err
		}
		if idx != 0 && !p.resumeEVPN {
			return fmt.Errorf("VLAN subinterface %d already exists outside startup recovery", idx)
		}
		v.subif = idx
	}
	if inspector, ok := p.client.(evpnInspector); ok {
		inv, err := inspector.InspectEVPN(ctx, bridge, v.local, v.accessPort())
		if err != nil {
			return err
		}
		if inv != nil {
			if plan.vlan.Outer != 0 && v.subif == 0 {
				return fmt.Errorf("missing VLAN subinterface for VNI %d", plan.vni)
			}
			if !p.resumeEVPN {
				return fmt.Errorf("dynamic bridge %d already exists outside startup recovery", plan.vni)
			}
			if plan.access != "" || plan.managedL3 {
				if err := p.resumeAccess(ctx, v); err != nil {
					return err
				}
			}
			if err := p.resumeIRB(ctx, v, inv); err != nil {
				return err
			}
			for peer, index := range inv.Tunnels {
				v.tunnels[peer] = &evpnTunnel{index: index, attached: true, up: true}
			}
			v.macs = inv.MACs
			v.aliases = inv.Aliases
			v.resumed = true
			p.evpnSync[plan.vni] = v
			p.log.Info("Resumed EVPN forwarding state", "vni", plan.vni, "tunnels", len(v.tunnels), "macs", len(v.macs))
			return nil
		}
	}
	if v.subif != 0 {
		return fmt.Errorf("missing managed bridge for VLAN subinterface %d", v.subif)
	}
	if err := p.client.AddBridgeDomain(ctx, bridge); err != nil {
		return fmt.Errorf("create dynamic bridge %d: %w", plan.vni, err)
	}
	p.evpnSync[plan.vni] = v
	if plan.access != "" || plan.managedL3 {
		if err := p.provisionAccess(ctx, v); err != nil {
			return errors.Join(err, p.removeDynamicVNI(context.WithoutCancel(ctx), v))
		}
	}
	if rollback != nil {
		*rollback = append(*rollback, func(ctx context.Context) error {
			return p.removeDynamicVNI(ctx, v)
		})
	}
	return nil
}

func (p *VPPPlugin) removeDynamicVNI(ctx context.Context, v *dynamicVNI) error {
	if err := p.syncAliases(ctx, v, nil, nil, false); err != nil {
		return err
	}
	if v.irb != nil {
		if err := p.syncIRB(ctx, v, frr.L3VNIState{}); err != nil {
			return err
		}
	}
	if err := p.reconcileEVPN(ctx, v, frr.EVPNState{}); err != nil {
		return err
	}
	if err := p.removeAccess(ctx, v); err != nil {
		return err
	}
	if err := p.client.DeleteBridgeDomain(ctx, v.plan.bridgeID); err != nil {
		return err
	}
	delete(p.evpnSync, v.plan.vni)
	return nil
}

// reconcileEVPN runs under p.mu. Only entries created by this VNI are
// withdrawn. A MAC can be installed only after its IMET tunnel is ready.
func (p *VPPPlugin) reconcileEVPN(ctx context.Context, v *dynamicVNI, want frr.EVPNState) error {
	bd := v.plan.bridgeID
	for mac, peer := range v.macs {
		if want.Peers[peer] && want.MACs[mac] == peer {
			continue
		}
		if err := p.client.SetEVPNMAC(ctx, v.tunnels[peer].index, bd, mac, false, v.plan.access != ""); err != nil {
			return fmt.Errorf("withdraw MAC %s: %w", net.HardwareAddr(mac[:]), err)
		}
		delete(v.macs, mac)
	}
	for peer, tunnel := range v.tunnels {
		if want.Peers[peer] {
			continue
		}
		if tunnel.up {
			if err := p.client.SetInterfaceDown(ctx, tunnel.index); err != nil {
				return err
			}
			tunnel.up = false
		}
		if tunnel.attached {
			if err := p.client.SetInterfaceL2Bridge(ctx, tunnel.index, bd, false); err != nil {
				return err
			}
			tunnel.attached = false
		}
		req := v.plan.request
		req.DestinationAddress = peer.AsSlice()
		if err := p.client.DeleteVXLAN(ctx, req); err != nil {
			return fmt.Errorf("withdraw VTEP %s: %w", peer, err)
		}
		delete(v.tunnels, peer)
	}
	var result error
	for _, peer := range slices.SortedFunc(maps.Keys(want.Peers), netip.Addr.Compare) {
		if err := p.ensureEVPNTunnel(ctx, v, peer); err != nil {
			result = errors.Join(result, fmt.Errorf("VTEP %s: %w", peer, err))
		}
	}
	for mac, peer := range want.MACs {
		tunnel := v.tunnels[peer]
		if tunnel == nil || !tunnel.up || v.macs[mac] == peer {
			continue
		}
		if err := p.client.SetEVPNMAC(ctx, tunnel.index, bd, mac, true, v.plan.access != ""); err != nil {
			return errors.Join(result, fmt.Errorf("install MAC %s: %w", net.HardwareAddr(mac[:]), err))
		}
		v.macs[mac] = peer
	}
	return result
}

func (p *VPPPlugin) ensureEVPNTunnel(ctx context.Context, v *dynamicVNI, peer netip.Addr) error {
	tunnel := v.tunnels[peer]
	if tunnel == nil {
		req := v.plan.request
		req.DestinationAddress = peer.AsSlice()
		iface, err := p.client.CreateVXLAN(ctx, req)
		if err != nil {
			return err
		}
		tunnel = &evpnTunnel{index: iface.SwIfIndex}
		v.tunnels[peer] = tunnel
	}
	if !tunnel.attached {
		if err := p.client.AttachEVPNTunnel(ctx, tunnel.index, v.plan.bridgeID); err != nil {
			return err
		}
		tunnel.attached = true
	}
	if v.plan.esi != "" {
		if err := p.client.(pkgvpp.MultihomingClient).SetEVPNFlood(ctx, tunnel.index, v.df); err != nil {
			return err
		}
	}
	if !tunnel.up {
		if err := p.client.SetInterfaceUp(ctx, tunnel.index); err != nil {
			return err
		}
		tunnel.up = true
	}
	return nil
}
