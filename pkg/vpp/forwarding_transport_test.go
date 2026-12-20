package vpp

import (
	"net/netip"
	"slices"
	"strings"
	"testing"

	ft "github.com/akam1o/arca-router/pkg/vpp/binapi/fib_types"
	vppif "github.com/akam1o/arca-router/pkg/vpp/binapi/interface"
	it "github.com/akam1o/arca-router/pkg/vpp/binapi/interface_types"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/ip"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/ip_types"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/mpls"
	"go.fd.io/govpp/binapi/fib"
	"go.fd.io/govpp/binapi/ip_neighbor"
	neighborip "go.fd.io/govpp/binapi/ip_types"
)

func wirePrefix(addr netip.Addr, bits uint8) ip_types.Prefix {
	return ip_types.Prefix{Address: ip_types.NewAddress(addr.AsSlice()), Len: bits}
}

func TestForwardingLookupInventory(t *testing.T) {
	for _, tc := range []struct {
		dst, via string
		bits     uint8
		mtu      uint32
		label    bool
	}{
		{"192.0.2.55", "192.0.2.1", 24, 1500, false},
		{"2001:db8::5", "2001:db8::1", 64, 1400, false},
		{"192.0.2.55", "192.0.2.1", 24, 1600, true},
	} {
		c, a := transportFixture(t)
		dst, via := netip.MustParseAddr(tc.dst), netip.MustParseAddr(tc.via)
		primary := ft.FibPath{SwIfIndex: 7, Weight: 2, Preference: 3, Proto: ft.FIB_API_PATH_NH_PROTO_IP4}
		if dst.Is6() {
			primary.Proto = ft.FIB_API_PATH_NH_PROTO_IP6
		}
		primary.Nh.Address = ip_types.NewAddress(via.AsSlice()).Un
		if tc.label {
			primary.NLabels = 2
			primary.LabelStack[0].Label = 16001
			primary.LabelStack[1].Label = 24001
		}
		a.MockReply(&ip.IPRouteLookupReply{Route: ip.IPRoute{TableID: 42, Prefix: wirePrefix(dst, tc.bits), Paths: []ft.FibPath{primary, {Type: ft.FIB_API_PATH_TYPE_DROP}}}})
		a.dump(&vppif.SwInterfaceDetails{SwIfIndex: 9}, &vppif.SwInterfaceDetails{SwIfIndex: 7, InterfaceName: "uplink", Flags: it.IF_STATUS_API_FLAG_ADMIN_UP | it.IF_STATUS_API_FLAG_LINK_UP, Mtu: []uint32{1500, 0, 1400, 1600}})
		neighbor := ip_neighbor.IPNeighbor{SwIfIndex: 7, IPAddress: neighborip.NewAddress(via.AsSlice()), MacAddress: [6]byte{2, 0, 0, 0, 0, 1}, Flags: ip_neighbor.IP_API_NEIGHBOR_FLAG_NO_FIB_ENTRY}
		other := neighbor
		other.SwIfIndex = 9
		other.MacAddress[5] = 2
		a.dump(&ip_neighbor.IPNeighborDetails{Neighbor: neighbor}, &ip_neighbor.IPNeighborDetails{Neighbor: other})
		got, err := c.LookupForwarding(t.Context(), 42, dst)
		if err != nil || got.Prefix != netip.PrefixFrom(dst, int(tc.bits)).Masked() || len(got.Paths) != 2 {
			t.Fatalf("%s: %+v %v", dst, got, err)
		}
		p := got.Paths[0]
		if p.Action != "normal" || p.NextHop != via || p.Interface != "uplink" || !p.AdminUp || !p.LinkUp || p.MTU != tc.mtu || !p.NeighborChecked || !p.NoNeighborRoute || p.NeighborMAC != "02:00:00:00:00:01" || p.Weight != 2 || p.Preference != 3 || got.Paths[1].Action != "drop" {
			t.Fatalf("paths: %+v", got.Paths)
		}
		if tc.label && !slices.Equal(p.Labels, []uint32{16001, 24001}) {
			t.Fatal(p.Labels)
		}
		var lookup ip.IPRouteLookup
		a.request(t, 0, &lookup)
		if lookup.TableID != 42 || lookup.Prefix.String() != netip.PrefixFrom(dst, dst.BitLen()).String() {
			t.Fatalf("FIB request: %+v", lookup)
		}
	}
}

func TestForwardingLookupRejectsWrongScope(t *testing.T) {
	c, a := transportFixture(t)
	ctx := t.Context()
	for _, bad := range []netip.Addr{{}, netip.MustParseAddr("::ffff:192.0.2.1"), netip.MustParseAddr("fe80::1%eth0")} {
		if _, err := c.LookupForwarding(ctx, 0, bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	dst := netip.MustParseAddr("192.0.2.5")
	for _, route := range []ip.IPRoute{
		{TableID: 1, Prefix: wirePrefix(dst, 24)},
		{Prefix: wirePrefix(netip.MustParseAddr("198.51.100.1"), 24)},
		{Prefix: wirePrefix(dst, 24), Paths: []ft.FibPath{{NLabels: 17}}},
	} {
		a.MockReply(&ip.IPRouteLookupReply{Route: route})
		if _, err := c.LookupForwarding(ctx, 0, dst); err == nil {
			t.Error("accepted mismatched or malformed route")
		}
	}
	a.MockReply(&ip.IPRouteLookupReply{Retval: -1})
	if _, err := c.LookupForwarding(ctx, 42, dst); err == nil || !strings.Contains(err.Error(), "table 42") {
		t.Fatal(err)
	}
}

func TestForwardingPrefixDistinguishesHostRoutes(t *testing.T) {
	dst := netip.MustParseAddr("192.0.2.5")
	cover := netip.MustParsePrefix("192.0.2.0/24")
	host := netip.PrefixFrom(dst, 32)
	for _, tc := range []struct {
		source string
		port   uint32
		want   netip.Prefix
	}{
		{"adjacency", 7, cover}, {"adjacency", 8, host}, {"api", 7, host}, {"cli", 7, host},
	} {
		c, a := transportFixture(t)
		a.MockReply(&ip.IPRouteLookupReply{Route: ip.IPRoute{Prefix: wirePrefix(dst, 32)}})
		a.MockReply(&ip.IPRouteLookupV2Reply{Route: ip.IPRouteV2{Prefix: wirePrefix(dst, 32), Src: 1, Paths: []ft.FibPath{{SwIfIndex: 7}}}})
		a.dump(&fib.FibSourceDetails{Src: fib.FibSource{ID: 1, Name: tc.source}}, &fib.FibSourceDetails{Src: fib.FibSource{ID: 2, Name: "interface"}})
		if tc.source == "adjacency" {
			a.MockReply(&ip.IPRouteLookupV2Reply{Route: ip.IPRouteV2{Prefix: wirePrefix(netip.MustParseAddr("192.0.2.1"), 24), Src: 2, Paths: []ft.FibPath{{SwIfIndex: tc.port}}}})
		}
		if got, err := c.LookupPrefix(t.Context(), dst, cover); err != nil || got != tc.want {
			t.Errorf("%s port %d: %s, %v", tc.source, tc.port, got, err)
		}
	}
}

func TestForwardingSegmentSelection(t *testing.T) {
	c, a := transportFixture(t)
	if _, err := c.LookupSegmentLabel(t.Context(), 3); err == nil {
		t.Fatal("reserved segment label accepted")
	}
	row := mpls.MplsRoute{MrLabel: 16001, MrPaths: []ft.FibPath{{Type: ft.FIB_API_PATH_TYPE_DROP}}}
	eos, other, multicast := row, row, row
	eos.MrEos = 1
	other.MrTableID = 1
	multicast.MrIsMulticast = true
	a.dump(&mpls.MplsRouteDetails{MrRoute: eos}, &mpls.MplsRouteDetails{MrRoute: other}, &mpls.MplsRouteDetails{MrRoute: multicast}, &mpls.MplsRouteDetails{MrRoute: row})
	if got, err := c.LookupSegmentLabel(t.Context(), 16001); err != nil || len(got) != 1 || got[0].Action != "drop" {
		t.Fatalf("segment paths: %+v %v", got, err)
	}
}
