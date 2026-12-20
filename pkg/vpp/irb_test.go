package vpp

import (
	"errors"
	"net/netip"
	"strings"
	"testing"

	ft "github.com/akam1o/arca-router/pkg/vpp/binapi/fib_types"
	vppif "github.com/akam1o/arca-router/pkg/vpp/binapi/interface"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/ip"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/ip_types"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/l2"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/vxlan"
	"go.fd.io/govpp/api"
	"go.fd.io/govpp/binapi/ip_neighbor"
	neighborip "go.fd.io/govpp/binapi/ip_types"
)

func TestGovppIRBDualStackLifecycle(t *testing.T) {
	c, a := transportFixture(t)
	ctx := t.Context()
	mac := [6]byte{2, 0, 0, 0, 0, 1}
	a.MockReply(&l2.BviCreateReply{SwIfIndex: 8})
	a.MockReply(&vppif.SwInterfaceSetTableReply{})
	a.MockReply(&vppif.SwInterfaceSetTableReply{})
	a.MockReply(&l2.SwInterfaceSetL2BridgeReply{})
	a.MockReply(&vppif.SwInterfaceSetFlagsReply{})
	a.MockReply(&ip.SwInterfaceIP4EnableDisableReply{})
	a.MockReply(&ip.SwInterfaceIP6EnableDisableReply{})
	idx, err := c.CreateIRB(ctx, 100001, 42, mac, true)
	if err != nil || idx != 8 {
		t.Fatalf("create: %d %v", idx, err)
	}
	var create l2.BviCreate
	a.request(t, 0, &create)
	if create.UserInstance != ^uint32(0) || create.Mac != mac {
		t.Fatalf("BVI: %+v", create)
	}
	for i := range 2 {
		var table vppif.SwInterfaceSetTable
		a.request(t, 1+i, &table)
		if table.IsIPv6 != (i == 1) || table.VrfID != 42 || table.SwIfIndex != 8 {
			t.Fatalf("table: %+v", table)
		}
	}
	var bridge l2.SwInterfaceSetL2Bridge
	a.request(t, 3, &bridge)
	if bridge.PortType != l2.L2_API_PORT_TYPE_BVI || !bridge.Enable || bridge.BdID != 100001 {
		t.Fatalf("bridge: %+v", bridge)
	}
	var v4 ip.SwInterfaceIP4EnableDisable
	var v6 ip.SwInterfaceIP6EnableDisable
	a.request(t, 5, &v4)
	a.request(t, 6, &v6)
	if v4.Enable || !v6.Enable {
		t.Fatalf("BVI protocol flags: %+v %+v", v4, v6)
	}
	a.MockReply(&vppif.SwInterfaceSetFlagsReply{})
	a.MockReply(&ip.SwInterfaceIP6EnableDisableReply{})
	a.MockReply(&l2.SwInterfaceSetL2BridgeReply{})
	a.MockReply(&l2.BviDeleteReply{})
	if err := c.DeleteIRB(ctx, idx, 100001, true); err != nil {
		t.Fatal(err)
	}
	a.request(t, 8, &v6)
	a.request(t, 9, &bridge)
	if v6.Enable || bridge.Enable || bridge.RxSwIfIndex != 8 {
		t.Fatal("removed BVI without releasing IPv6 and bridge")
	}
}

func TestGovppIRBCreateCleanup(t *testing.T) {
	for _, attached := range []bool{false, true} {
		c, a := transportFixture(t)
		a.MockReply(&l2.BviCreateReply{SwIfIndex: 9})
		deleteAt := 2
		if attached {
			a.MockReply(&vppif.SwInterfaceSetTableReply{})
			a.MockReply(&l2.SwInterfaceSetL2BridgeReply{})
			a.MockReply(&vppif.SwInterfaceSetFlagsReply{Retval: -1})
			a.MockReply(&vppif.SwInterfaceSetFlagsReply{})
			a.MockReply(&l2.SwInterfaceSetL2BridgeReply{})
			deleteAt = 6
		} else {
			a.MockReply(&vppif.SwInterfaceSetTableReply{Retval: -1})
		}
		a.MockReply(&l2.BviDeleteReply{Retval: -2})
		idx, err := c.CreateIRB(t.Context(), 100, 42, [6]byte{2, 0, 0, 0, 0, 1}, false)
		if idx != 0 || !errors.Is(err, api.VPPApiError(-1)) || !errors.Is(err, api.VPPApiError(-2)) {
			t.Fatalf("create and cleanup: %d %v", idx, err)
		}
		var del l2.BviDelete
		a.request(t, deleteAt, &del)
		if del.SwIfIndex != 9 {
			t.Fatalf("wrong BVI deleted: %+v", del)
		}
	}
}

func TestGovppIRBMappedNextHop(t *testing.T) {
	c, a := transportFixture(t)
	ctx := t.Context()
	peer := netip.MustParseAddr("::ffff:192.0.2.9")
	dst := netip.MustParsePrefix("2001:db8:9::/64")
	mac := [6]byte{2, 0, 0, 0, 0, 9}
	if err := c.SetIRBRoute(ctx, 42, 8, dst, peer.Unmap(), true); err == nil {
		t.Fatal("mixed families accepted")
	}
	for i, add := range []bool{true, false} {
		a.MockReply(&ip_neighbor.IPNeighborAddDelReply{})
		a.MockReply(&ip.IPRouteAddDelReply{})
		if err := c.SetIRBNeighbor(ctx, 8, peer, mac, add); err != nil {
			t.Fatal(err)
		}
		if err := c.SetIRBRoute(ctx, 42, 8, dst, peer, add); err != nil {
			t.Fatal(err)
		}
		var n ip_neighbor.IPNeighborAddDel
		var r ip.IPRouteAddDel
		a.request(t, i*2, &n)
		a.request(t, i*2+1, &r)
		flags := ip_neighbor.IP_API_NEIGHBOR_FLAG_STATIC | ip_neighbor.IP_API_NEIGHBOR_FLAG_NO_FIB_ENTRY
		if n.IsAdd != add || n.Neighbor.Flags != flags || n.Neighbor.IPAddress.Af != neighborip.ADDRESS_IP6 || n.Neighbor.IPAddress.Un.GetIP6() != peer.As16() {
			t.Fatalf("neighbor: %+v", n)
		}
		if r.IsAdd != add || !r.IsMultipath || r.Route.TableID != 42 || len(r.Route.Paths) != 1 || r.Route.Paths[0].Proto != ft.FIB_API_PATH_NH_PROTO_IP6 || r.Route.Paths[0].Nh.Address.GetIP6() != peer.As16() {
			t.Fatalf("route: %+v", r)
		}
	}
}

func TestGovppEVPNRecoverTransitRoutes(t *testing.T) {
	local, peer := netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.9")
	dst := netip.MustParsePrefix("198.51.100.0/24")
	mac := [6]byte{2, 0, 0, 0, 0, 9}
	router := [6]byte{2, 0, 0, 0, 0, 1}
	bd := BridgeDomain{ID: 5000, Tag: "arca:5000", Forward: true}
	for _, tc := range []struct{ name, want string }{
		{"match", ""}, {"foreign bridge", "conflicting bridge"}, {"wrong VNI", "unrecognized ports"},
		{"movable", "mobility mode"}, {"dynamic neighbor", "unexpected IRB neighbor"}, {"duplicate", "unexpected IRB path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			c, a := transportFixture(t)
			bridge := &l2.BridgeDomainDetails{BdID: 5000, BdTag: bd.Tag, Forward: true, BviSwIfIndex: 8, SwIfDetails: []l2.BridgeDomainSwIf{{SwIfIndex: 8}, {SwIfIndex: 9, Shg: 1}}}
			tunnel := &vxlan.VxlanTunnelV2Details{SwIfIndex: 9, Vni: 5000, SrcAddress: ip_types.NewAddress(local.AsSlice()), DstAddress: ip_types.NewAddress(peer.AsSlice()), DstPort: 4789}
			if tc.name == "foreign bridge" {
				bridge.BdTag = "other"
			}
			if tc.name == "wrong VNI" {
				tunnel.Vni++
			}
			a.dump(bridge)
			a.dump(tunnel)
			a.dump(&l2.L2FibTableDetails{BdID: 5000, SwIfIndex: 8, Mac: router, BviMac: true, StaticMac: true},
				&l2.L2FibTableDetails{BdID: 5000, SwIfIndex: 9, Mac: mac, StaticMac: tc.name != "movable"})
			inv, err := c.InspectEVPN(ctx, bd, local, 0)
			if err != nil {
				if tc.want == "" || !strings.Contains(err.Error(), tc.want) || inv != nil {
					t.Fatalf("inventory: %+v %v", inv, err)
				}
				return
			}
			if inv == nil || inv.BVI != 8 || inv.RouterMAC != router || inv.Tunnels[peer] != 9 || inv.MACs[mac] != peer {
				t.Fatalf("inventory: %+v", inv)
			}
			a.MockReply(&vppif.SwInterfaceGetTableReply{VrfID: 42})
			a.dump()
			a.dump()
			n := ip_neighbor.IPNeighbor{SwIfIndex: 8, IPAddress: neighborip.NewAddress(peer.AsSlice()), MacAddress: mac, Flags: ip_neighbor.IP_API_NEIGHBOR_FLAG_STATIC}
			if tc.name == "dynamic neighbor" {
				n.Flags = 0
			}
			a.dump(&ip_neighbor.IPNeighborDetails{Neighbor: n})
			path := ft.FibPath{SwIfIndex: 8, Weight: 1}
			path.Nh.Address.SetIP4(peer.As4())
			paths := []ft.FibPath{{SwIfIndex: 12}, path}
			if tc.name == "duplicate" {
				paths = append(paths, path)
			}
			a.dump(&ip.IPRouteDetails{Route: ip.IPRoute{TableID: 42, Prefix: wirePrefix(dst.Addr(), 24), Paths: paths}})
			neighbors, routes, err := c.InspectIRB(ctx, inv, 42, "", "", false)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) || neighbors != nil || routes != nil {
					t.Fatalf("partial recovery: %v %v %v", neighbors, routes, err)
				}
				return
			}
			if err != nil || neighbors[peer] != mac || len(routes) != 1 || !routes[dst][peer] {
				t.Fatalf("recovery: %v %v %v", neighbors, routes, err)
			}
		})
	}
}
