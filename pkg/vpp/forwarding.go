package vpp

import (
	"context"
	"fmt"
	"io"
	"math"
	"net"
	"net/netip"
	"strings"

	"github.com/akam1o/arca-router/pkg/vpp/binapi/fib_types"
	vppif "github.com/akam1o/arca-router/pkg/vpp/binapi/interface"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/interface_types"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/ip"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/ip_types"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/mpls"
	"go.fd.io/govpp/binapi/fib"
	neighborif "go.fd.io/govpp/binapi/interface_types"
	"go.fd.io/govpp/binapi/ip_neighbor"
	neighborip "go.fd.io/govpp/binapi/ip_types"
)

type ForwardingReader interface {
	LookupForwarding(context.Context, uint32, netip.Addr) (ForwardingRoute, error)
	LookupSegmentLabel(context.Context, uint32) ([]ForwardingPath, error)
}

type ForwardingRoute struct {
	Prefix netip.Prefix
	Paths  []ForwardingPath
}

type ForwardingPath struct {
	Action, Interface, NeighborMAC   string
	NextHop                          netip.Addr
	Index, Table, MTU                uint32
	Labels                           []uint32
	Preference, Weight               uint8
	AdminUp, LinkUp, NeighborChecked bool
	NoNeighborRoute                  bool
}

// LookupForwarding returns the longest matching VPP FIB entry. Report every
// candidate; an address pair alone cannot determine a transport flow's hash.
func (c *govppClient) LookupForwarding(ctx context.Context, table uint32, dst netip.Addr) (ForwardingRoute, error) {
	prefix, paths, err := c.lookupFIB(ctx, table, dst)
	if err != nil {
		return ForwardingRoute{}, err
	}
	out := ForwardingRoute{Prefix: prefix}
	out.Paths, err = c.forwardingPaths(ctx, dst, paths)
	return out, err
}

// LookupPrefix compares routing entries, not VPP's learned neighbor host
// entries. Never ignore a CLI/API host route just because a cover exists.
func (c *govppClient) LookupPrefix(ctx context.Context, dst netip.Addr, cover netip.Prefix) (netip.Prefix, error) {
	match, _, err := c.lookupFIB(ctx, 0, dst)
	if err != nil || !match.IsSingleIP() || !cover.Contains(dst) || cover.IsSingleIP() {
		return match, err
	}
	svc := ip.NewServiceClient(c.conn)
	exact := func(p netip.Prefix) (ip.IPRouteV2, error) {
		reply, err := svc.IPRouteLookupV2(ctx, &ip.IPRouteLookupV2{
			Exact: 1, Prefix: ip_types.Prefix{Address: ip_types.NewAddress(p.Addr().AsSlice()), Len: uint8(p.Bits())},
		})
		if err != nil {
			return ip.IPRouteV2{}, err
		}
		// Connected routes may carry the interface address (e.g. .1/24).
		got, err := netip.ParsePrefix(reply.Route.Prefix.String())
		if err != nil || reply.Route.TableID != 0 || got.Masked() != p {
			return ip.IPRouteV2{}, fmt.Errorf("unexpected VPP route for %s", p)
		}
		return reply.Route, nil
	}
	host, err := exact(match)
	if err != nil {
		return netip.Prefix{}, err
	}
	dump, err := fib.NewServiceClient(c.conn).FibSourceDump(ctx, &fib.FibSourceDump{})
	if err != nil {
		return netip.Prefix{}, err
	}
	sources := make(map[uint8]string)
	for {
		row, err := dump.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return netip.Prefix{}, err
		}
		sources[row.Src.ID] = row.Src.Name
	}
	if sources[host.Src] != "adjacency" {
		return match, nil
	}
	network, err := exact(cover)
	if err != nil {
		return netip.Prefix{}, err
	}
	if sameAttachedNetwork(host, network, sources) {
		return cover, nil
	}
	return match, nil
}

func sameAttachedNetwork(host, network ip.IPRouteV2, sources map[uint8]string) bool {
	return sources[host.Src] == "adjacency" && sources[network.Src] == "interface" &&
		len(host.Paths) == 1 && len(network.Paths) == 1 &&
		host.Paths[0].SwIfIndex != math.MaxUint32 && host.Paths[0].SwIfIndex == network.Paths[0].SwIfIndex
}

func (c *govppClient) lookupFIB(ctx context.Context, table uint32, dst netip.Addr) (netip.Prefix, []fib_types.FibPath, error) {
	if c.conn == nil || !dst.IsValid() || dst.Is4In6() || dst.Zone() != "" {
		return netip.Prefix{}, nil, fmt.Errorf("forwarding lookup requires a VPP connection and a native IP address")
	}
	prefix := ip_types.Prefix{Address: ip_types.NewAddress(dst.AsSlice()), Len: uint8(dst.BitLen())}
	reply, err := ip.NewServiceClient(c.conn).IPRouteLookup(ctx, &ip.IPRouteLookup{TableID: table, Prefix: prefix})
	if err != nil {
		return netip.Prefix{}, nil, fmt.Errorf("lookup %s in table %d: %w", dst, table, err)
	}
	match, err := netip.ParsePrefix(reply.Route.Prefix.String())
	if err != nil || reply.Route.TableID != table || !match.Contains(dst) {
		return netip.Prefix{}, nil, fmt.Errorf("unexpected VPP route for %s in table %d", dst, table)
	}
	return match.Masked(), reply.Route.Paths, nil
}

// LookupSegmentLabel resolves a non-bottom-of-stack SR-MPLS adjacency.
func (c *govppClient) LookupSegmentLabel(ctx context.Context, label uint32) ([]ForwardingPath, error) {
	if c.conn == nil || !validVPNLabel(label) {
		return nil, fmt.Errorf("invalid MPLS lookup for label %d", label)
	}
	dump, err := mpls.NewServiceClient(c.conn).MplsRouteDump(ctx, &mpls.MplsRouteDump{})
	if err != nil {
		return nil, err
	}
	var paths []fib_types.FibPath
	for {
		row, err := dump.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		r := row.MrRoute
		if r.MrTableID == 0 && r.MrLabel == label && r.MrEos == 0 && !r.MrIsMulticast {
			paths = append(paths, r.MrPaths...)
		}
	}
	return c.forwardingPaths(ctx, netip.Addr{}, paths)
}

func (c *govppClient) forwardingPaths(ctx context.Context, dst netip.Addr, paths []fib_types.FibPath) ([]ForwardingPath, error) {
	var out []ForwardingPath
	for _, raw := range paths {
		path, err := decodeForwardingPath(dst, raw)
		if err != nil {
			return out, err
		}
		if path.Action == "normal" && path.Index != math.MaxUint32 {
			if err := c.inspectEgress(ctx, &path, dst); err != nil {
				return out, err
			}
		}
		out = append(out, path)
	}
	return out, nil
}

func decodeForwardingPath(dst netip.Addr, raw fib_types.FibPath) (ForwardingPath, error) {
	path := ForwardingPath{
		Index: raw.SwIfIndex, Table: raw.TableID,
		Preference: raw.Preference, Weight: raw.Weight,
		Action: strings.ToLower(strings.TrimPrefix(raw.Type.String(), "FIB_API_PATH_TYPE_")),
	}
	if int(raw.NLabels) > len(raw.LabelStack) {
		return path, fmt.Errorf("invalid VPP label count %d", raw.NLabels)
	}
	for _, label := range raw.LabelStack[:raw.NLabels] {
		path.Labels = append(path.Labels, label.Label)
	}
	if raw.Type == fib_types.FIB_API_PATH_TYPE_NORMAL {
		switch raw.Proto {
		case fib_types.FIB_API_PATH_NH_PROTO_IP4:
			path.NextHop = netip.AddrFrom4(raw.Nh.Address.GetIP4())
		case fib_types.FIB_API_PATH_NH_PROTO_IP6:
			path.NextHop = netip.AddrFrom16(raw.Nh.Address.GetIP6())
		}
		if path.NextHop.IsUnspecified() {
			path.NextHop = dst
		}
	}
	return path, nil
}

func (c *govppClient) inspectEgress(ctx context.Context, path *ForwardingPath, dst netip.Addr) error {
	dump, err := vppif.NewServiceClient(c.conn).SwInterfaceDump(ctx, &vppif.SwInterfaceDump{SwIfIndex: interface_types.InterfaceIndex(path.Index)})
	if err != nil {
		return err
	}
	for {
		row, err := dump.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if uint32(row.SwIfIndex) != path.Index {
			continue
		}
		iface := convertToInterface(row)
		path.Interface, path.AdminUp, path.LinkUp = iface.Name, iface.AdminUp, iface.LinkUp
		// VPP MTU slots: L3, IPv4, IPv6, MPLS. Zero inherits L3.
		slot := 1
		if dst.Is6() {
			slot = 2
		}
		if !dst.IsValid() || len(path.Labels) > 0 {
			slot = 3
		}
		if len(row.Mtu) > slot {
			path.MTU = row.Mtu[slot]
			if path.MTU == 0 {
				path.MTU = row.Mtu[0]
			}
		}
	}
	if path.Interface == "" || !path.NextHop.IsValid() {
		return nil
	}
	af := neighborip.ADDRESS_IP4
	if path.NextHop.Is6() {
		af = neighborip.ADDRESS_IP6
	}
	neighbors, err := ip_neighbor.NewServiceClient(c.conn).IPNeighborDump(ctx, &ip_neighbor.IPNeighborDump{SwIfIndex: neighborif.InterfaceIndex(path.Index), Af: af})
	if err != nil {
		return err
	}
	for {
		row, err := neighbors.Recv()
		if err == io.EOF {
			path.NeighborChecked = true
			return nil
		}
		if err != nil {
			return err
		}
		n := row.Neighbor
		if uint32(n.SwIfIndex) == path.Index && n.IPAddress == neighborip.NewAddress(path.NextHop.AsSlice()) {
			path.NeighborMAC = net.HardwareAddr(n.MacAddress[:]).String()
			path.NoNeighborRoute = n.Flags&ip_neighbor.IP_API_NEIGHBOR_FLAG_NO_FIB_ENTRY != 0
		}
	}
}
