package vpp

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/netip"

	"github.com/akam1o/arca-router/pkg/vpp/binapi/l2"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/vxlan"
)

// EVPNInventory contains only forwarding state on a verified managed bridge.
type EVPNInventory struct {
	Aliases   map[[6]byte]bool
	BVI       uint32
	RouterMAC [6]byte
	Tunnels   map[netip.Addr]uint32
	MACs      map[[6]byte]netip.Addr
}

// InspectEVPN returns nil for an absent bridge. Never adopt an unrelated
// bridge, port or FIB entry just because the numeric VNI matches.
func (c *govppClient) InspectEVPN(ctx context.Context, bd BridgeDomain, local netip.Addr, access uint32) (*EVPNInventory, error) {
	if c.conn == nil {
		return nil, fmt.Errorf("not connected to VPP")
	}
	svc := l2.NewServiceClient(c.conn)
	bridges, err := svc.BridgeDomainDump(ctx, &l2.BridgeDomainDump{BdID: math.MaxUint32, SwIfIndex: math.MaxUint32})
	if err != nil {
		return nil, err
	}
	var found *l2.BridgeDomainDetails
	for {
		b, err := bridges.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if b.BdID == bd.ID {
			found = b
		}
	}
	if found == nil {
		return nil, nil
	}
	if found.BdTag != bd.Tag || found.Flood != bd.Flood || found.UuFlood != bd.UUFlood || !found.Forward || found.Learn != bd.Learn || found.MacAge != bd.AgeMinutes {
		return nil, fmt.Errorf("conflicting bridge domain %d", bd.ID)
	}
	members := make(map[uint32]uint8)
	for _, m := range found.SwIfDetails {
		members[uint32(m.SwIfIndex)] = m.Shg
	}
	if access != 0 {
		if shg, ok := members[access]; !ok || shg != 0 {
			return nil, fmt.Errorf("access port mismatch on bridge %d", bd.ID)
		}
		delete(members, access)
	}
	inv := &EVPNInventory{Tunnels: make(map[netip.Addr]uint32), MACs: make(map[[6]byte]netip.Addr)}
	if idx := uint32(found.BviSwIfIndex); idx != math.MaxUint32 && idx != 0 {
		if shg, ok := members[idx]; !ok || shg != 0 {
			return nil, fmt.Errorf("unexpected BVI on bridge %d", bd.ID)
		}
		inv.BVI = idx
		delete(members, idx)
	}
	peers := make(map[uint32]netip.Addr)
	tunnels, err := vxlan.NewServiceClient(c.conn).VxlanTunnelV2Dump(ctx, &vxlan.VxlanTunnelV2Dump{SwIfIndex: math.MaxUint32})
	if err != nil {
		return nil, err
	}
	for {
		t, err := tunnels.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		idx := uint32(t.SwIfIndex)
		if members[idx] != 1 || t.Vni != bd.ID || t.SrcAddress.String() != local.String() || t.DstPort != 4789 || t.EncapVrfID != 0 {
			continue
		}
		peer, err := netip.ParseAddr(t.DstAddress.String())
		if err != nil || !peer.Is4() || !peer.IsGlobalUnicast() || peer == local || inv.Tunnels[peer] != 0 {
			return nil, fmt.Errorf("unexpected VXLAN destination on port %d", idx)
		}
		inv.Tunnels[peer], peers[idx] = idx, peer
		delete(members, idx)
	}
	if len(members) != 0 {
		return nil, fmt.Errorf("unrecognized ports on bridge %d: %v", bd.ID, members)
	}
	fib, err := svc.L2FibTableDump(ctx, &l2.L2FibTableDump{BdID: bd.ID})
	if err != nil {
		return nil, err
	}
	for {
		m, err := fib.Recv()
		if err == io.EOF {
			return inv, nil
		}
		if err != nil {
			return nil, err
		}
		if m.BdID != bd.ID || (access != 0 && uint32(m.SwIfIndex) == access && !m.StaticMac) {
			continue
		}
		if bd.SegmentAliases && access != 0 && uint32(m.SwIfIndex) == access && m.StaticMac && !m.FilterMac && !m.BviMac && m.Mac != [6]byte{} && m.Mac[0]&1 == 0 {
			if inv.Aliases == nil {
				inv.Aliases = make(map[[6]byte]bool)
			}
			inv.Aliases[m.Mac] = true
			continue
		}
		if inv.BVI != 0 && uint32(m.SwIfIndex) == inv.BVI && m.BviMac && m.StaticMac && !m.FilterMac && inv.RouterMAC == [6]byte{} {
			inv.RouterMAC = m.Mac
			continue
		}
		peer, ok := peers[uint32(m.SwIfIndex)]
		if !ok || m.FilterMac || m.BviMac || m.Mac[0]&1 != 0 || m.Mac == [6]byte{} {
			return nil, fmt.Errorf("unexpected MAC on bridge %d", bd.ID)
		}
		if m.StaticMac != (access == 0) {
			return nil, fmt.Errorf("incompatible MAC mobility mode on bridge %d", bd.ID)
		}
		inv.MACs[m.Mac] = peer
	}
}
