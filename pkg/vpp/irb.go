package vpp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"

	"github.com/akam1o/arca-router/pkg/vpp/binapi/fib_types"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/interface_types"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/ip"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/ip_types"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/l2"
	neighborif "go.fd.io/govpp/binapi/interface_types"
	"go.fd.io/govpp/binapi/ip_neighbor"
	neighborip "go.fd.io/govpp/binapi/ip_types"
)

// InspectIRB checks the BVI on an already verified bridge. Only recover
// paths through that BVI with matching static neighbors and tunnel MACs.
func (c *govppClient) InspectIRB(ctx context.Context, inv *EVPNInventory, table uint32, gateway, gateway6 string, dual bool) (map[netip.Addr][6]byte, map[netip.Prefix]map[netip.Addr]bool, error) {
	idx := inv.BVI
	actual, err := c.GetInterfaceTable(ctx, idx, false)
	if err != nil || actual != table || table == 0 {
		return nil, nil, fmt.Errorf("unexpected table on BVI %d: %d (%v)", idx, actual, err)
	}
	addresses, err := c.getInterfaceAddresses(ctx, idx)
	if err != nil {
		return nil, nil, err
	}
	if dual {
		actual, err := c.GetInterfaceTable(ctx, idx, true)
		if err != nil || actual != table {
			return nil, nil, fmt.Errorf("unexpected IPv6 table on BVI %d", idx)
		}
	}
	expected := map[string]bool{}
	if gateway != "" {
		expected[gateway] = true
	}
	if gateway6 != "" {
		expected[gateway6] = true
	}
	for _, addr := range addresses {
		if addr.IP.IsLinkLocalUnicast() && dual {
			continue
		}
		if !expected[addr.String()] {
			return nil, nil, fmt.Errorf("unexpected BVI address %s", addr)
		}
		delete(expected, addr.String())
	}
	if len(expected) != 0 {
		return nil, nil, fmt.Errorf("missing gateway on BVI %d: %v", idx, expected)
	}
	if gateway != "" {
		return nil, nil, nil
	}
	neighbors := make(map[netip.Addr][6]byte)
	routes := make(map[netip.Prefix]map[netip.Addr]bool)
	for _, af := range []neighborip.AddressFamily{neighborip.ADDRESS_IP4, neighborip.ADDRESS_IP6} {
		v6 := af == neighborip.ADDRESS_IP6
		if v6 && !dual {
			break
		}
		dump, err := ip_neighbor.NewServiceClient(c.conn).IPNeighborDump(ctx, &ip_neighbor.IPNeighborDump{SwIfIndex: neighborif.InterfaceIndex(idx), Af: af})
		if err != nil {
			return nil, nil, err
		}
		for {
			row, err := dump.Recv()
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, nil, err
			}
			n := row.Neighbor
			peer := netip.AddrFrom4(n.IPAddress.Un.GetIP4())
			if v6 {
				peer = netip.AddrFrom16(n.IPAddress.Un.GetIP6())
			}
			if uint32(n.SwIfIndex) != idx || inv.MACs[n.MacAddress] != peer.Unmap() || n.Flags&ip_neighbor.IP_API_NEIGHBOR_FLAG_STATIC == 0 {
				return nil, nil, fmt.Errorf("unexpected IRB neighbor %s", peer)
			}
			neighbors[peer] = n.MacAddress
		}
		fib, err := ip.NewServiceClient(c.conn).IPRouteDump(ctx, &ip.IPRouteDump{Table: ip.IPTable{TableID: table, IsIP6: v6}})
		if err != nil {
			return nil, nil, err
		}
		for {
			row, err := fib.Recv()
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, nil, err
			}
			for _, path := range row.Route.Paths {
				if path.SwIfIndex != idx {
					continue
				}
				peer := netip.AddrFrom4(path.Nh.Address.GetIP4())
				if v6 {
					peer = netip.AddrFrom16(path.Nh.Address.GetIP6())
				}
				dst, err := netip.ParsePrefix(row.Route.Prefix.String())
				if err != nil || row.Route.TableID != table || neighbors[peer] == [6]byte{} || path.Weight != 1 || routes[dst][peer] {
					return nil, nil, fmt.Errorf("unexpected IRB path %s via %s", dst, peer)
				}
				if routes[dst] == nil {
					routes[dst] = make(map[netip.Addr]bool)
				}
				routes[dst][peer] = true
			}
		}
	}
	return neighbors, routes, nil
}

// IRBClient supplies the additional operations for Ethernet-encapsulated
// symmetric IRB. Only the BVI belongs to the tenant IP table.
type IRBClient interface {
	CreateIRB(context.Context, uint32, uint32, [6]byte, bool) (uint32, error)
	DeleteIRB(context.Context, uint32, uint32, bool) error
	SetIRBNeighbor(context.Context, uint32, netip.Addr, [6]byte, bool) error
	SetIRBRoute(context.Context, uint32, uint32, netip.Prefix, netip.Addr, bool) error
}

func (c *govppClient) CreateIRB(ctx context.Context, bd, table uint32, mac [6]byte, dual bool) (uint32, error) {
	if c.conn == nil || table == 0 || bd == 0 || mac == [6]byte{} || mac[0]&1 != 0 {
		return 0, fmt.Errorf("invalid IRB parameters")
	}
	svc := l2.NewServiceClient(c.conn)
	// A 24-bit VNI can exceed VPP's BVI instance range.
	reply, err := svc.BviCreate(ctx, &l2.BviCreate{UserInstance: ^uint32(0), Mac: mac})
	if err != nil {
		return 0, err
	}
	idx := uint32(reply.SwIfIndex)
	attached := false
	err = c.SetInterfaceTable(ctx, idx, table, false)
	if err == nil && dual {
		err = c.SetInterfaceTable(ctx, idx, table, true)
	}
	if err == nil {
		_, err = svc.SwInterfaceSetL2Bridge(ctx, &l2.SwInterfaceSetL2Bridge{
			RxSwIfIndex: reply.SwIfIndex, BdID: bd, PortType: l2.L2_API_PORT_TYPE_BVI, Enable: true,
		})
		attached = err == nil
	}
	if err == nil {
		err = c.SetInterfaceUp(ctx, idx)
	}
	if err == nil {
		// VPP's sw_interface_ip4_enable_disable toggles the
		// ip4-not-enabled feature. Disable that drop on an unnumbered BVI.
		_, err = ip.NewServiceClient(c.conn).SwInterfaceIP4EnableDisable(ctx, &ip.SwInterfaceIP4EnableDisable{
			SwIfIndex: reply.SwIfIndex, Enable: false,
		})
	}
	if err == nil && dual {
		_, err = ip.NewServiceClient(c.conn).SwInterfaceIP6EnableDisable(ctx, &ip.SwInterfaceIP6EnableDisable{SwIfIndex: reply.SwIfIndex, Enable: true})
	}
	if err != nil {
		cleanup := context.WithoutCancel(ctx)
		if attached {
			return 0, errors.Join(err, c.DeleteIRB(cleanup, idx, bd, false))
		}
		_, removeErr := svc.BviDelete(cleanup, &l2.BviDelete{SwIfIndex: reply.SwIfIndex})
		return 0, errors.Join(err, removeErr)
	}
	return idx, nil
}

func (c *govppClient) DeleteIRB(ctx context.Context, idx, bd uint32, dual bool) error {
	if c.conn == nil {
		return fmt.Errorf("not connected to VPP")
	}
	i := interface_types.InterfaceIndex(idx)
	if err := c.SetInterfaceDown(ctx, idx); err != nil {
		return err
	}
	if dual {
		// Release the explicit IPv6 link reference before deleting the BVI.
		if _, err := ip.NewServiceClient(c.conn).SwInterfaceIP6EnableDisable(ctx, &ip.SwInterfaceIP6EnableDisable{SwIfIndex: i}); err != nil {
			return err
		}
	}
	if err := c.SetInterfaceL2Bridge(ctx, idx, bd, false); err != nil {
		return err
	}
	_, err := l2.NewServiceClient(c.conn).BviDelete(ctx, &l2.BviDelete{SwIfIndex: i})
	return err
}

func (c *govppClient) SetIRBNeighbor(ctx context.Context, idx uint32, peer netip.Addr, mac [6]byte, add bool) error {
	if c.conn == nil || !peer.Unmap().Is4() || !peer.Unmap().IsGlobalUnicast() || idx == 0 {
		return fmt.Errorf("invalid IRB next hop")
	}
	address := neighborip.NewAddress(peer.AsSlice())
	// net.IP.To4 collapses FRR's IPv4-mapped IPv6 next hop. Preserve its
	// family so VPP builds an Ethernet IPv6 rewrite on the transit BVI.
	if peer.Is4In6() {
		address.Af = neighborip.ADDRESS_IP6
		address.Un.SetIP6(peer.As16())
	}
	_, err := ip_neighbor.NewServiceClient(c.conn).IPNeighborAddDel(ctx, &ip_neighbor.IPNeighborAddDel{
		IsAdd: add, Neighbor: ip_neighbor.IPNeighbor{
			SwIfIndex: neighborif.InterfaceIndex(idx), IPAddress: address,
			MacAddress: mac, Flags: ip_neighbor.IP_API_NEIGHBOR_FLAG_STATIC | ip_neighbor.IP_API_NEIGHBOR_FLAG_NO_FIB_ENTRY,
		},
	})
	return err
}

func (c *govppClient) SetIRBRoute(ctx context.Context, table, idx uint32, dst netip.Prefix, peer netip.Addr, add bool) error {
	if c.conn == nil || table == 0 || idx == 0 || !peer.Unmap().Is4() || !dst.IsValid() || peer.Is6() != dst.Addr().Is6() {
		return fmt.Errorf("invalid IRB route")
	}
	prefix, err := ip_types.ParsePrefix(dst.String())
	if err != nil {
		return err
	}
	path := fib_types.FibPath{SwIfIndex: idx, Weight: 1, Nh: fib_types.FibPathNh{Address: ip_types.NewAddress(peer.AsSlice()).Un}}
	if peer.Is4In6() {
		path.Proto = fib_types.FIB_API_PATH_NH_PROTO_IP6
		path.Nh.Address.SetIP6(peer.As16())
	}
	_, err = ip.NewServiceClient(c.conn).IPRouteAddDel(ctx, &ip.IPRouteAddDel{
		IsAdd: add, IsMultipath: true, Route: ip.IPRoute{
			TableID: table, Prefix: prefix, Paths: []fib_types.FibPath{path},
		},
	})
	return err
}
