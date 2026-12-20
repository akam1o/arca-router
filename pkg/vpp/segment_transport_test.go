package vpp

import (
	"net/netip"
	"slices"
	"testing"

	ft "github.com/akam1o/arca-router/pkg/vpp/binapi/fib_types"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/ip"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/mpls"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/sr"
	sm "github.com/akam1o/arca-router/pkg/vpp/binapi/sr_mpls"
	st "github.com/akam1o/arca-router/pkg/vpp/binapi/sr_types"
)

func TestGovppServiceAndTransportLabels(t *testing.T) {
	ctx := t.Context()
	c, a := transportFixture(t)
	via := netip.MustParseAddr("192.0.2.1")
	r := VPNv6Route{Table: 42, Interface: 7, Prefix: netip.MustParsePrefix("2001:db8::/48"), NextHop: via, Transport: 16, Service: 1<<20 - 1}
	if c.SetVPNLabel(ctx, 15, 42, true, true) == nil || c.SetVPNLabel(ctx, 1<<20, 42, false, true) == nil || c.SetVPNLabel(ctx, 16, 0, false, true) == nil {
		t.Fatal("invalid service binding accepted")
	}
	bad := r
	bad.Prefix = netip.MustParsePrefix("2001:db8::1/48")
	if c.SetVPNv6Route(ctx, bad, true) == nil {
		t.Fatal("unmasked prefix accepted")
	}
	for i, add := range []bool{true, false} {
		a.MockReply(&mpls.MplsRouteAddDelReply{})
		a.MockReply(&ip.IPRouteAddDelReply{})
		if err := c.SetVPNLabel(ctx, r.Service, r.Table, true, add); err != nil {
			t.Fatal(err)
		}
		if err := c.SetVPNv6Route(ctx, r, add); err != nil {
			t.Fatal(err)
		}
		var service mpls.MplsRouteAddDel
		var route ip.IPRouteAddDel
		a.request(t, 2*i, &service)
		a.request(t, 2*i+1, &route)
		s := service.MrRoute
		if service.MrIsAdd != add || s.MrEos != 1 || s.MrLabel != r.Service || s.MrEosProto != uint8(ft.FIB_API_PATH_NH_PROTO_IP6) || len(s.MrPaths) != 1 || s.MrPaths[0].TableID != 42 || s.MrPaths[0].SwIfIndex != ^uint32(0) {
			t.Fatalf("service: %+v", service)
		}
		if route.IsAdd != add || !route.IsMultipath || route.Route.TableID != 42 || route.Route.Prefix.String() != r.Prefix.String() || len(route.Route.Paths) != 1 {
			t.Fatalf("route: %+v", route)
		}
		p := route.Route.Paths[0]
		if p.SwIfIndex != 7 || p.Nh.Address.GetIP4() != via.As4() || p.NLabels != 2 || p.LabelStack[0].Label != r.Transport || p.LabelStack[1].Label != r.Service {
			t.Fatalf("stack: %+v", p)
		}
	}
	for i, label := range []SegmentLabel{{Label: 16000}, {Label: 16001, Interface: 7, NextHop: via, OutLabel: 3}} {
		a.MockReply(&mpls.MplsRouteAddDelReply{})
		if err := c.SetSegmentLabel(ctx, label, true); err != nil {
			t.Fatal(err)
		}
		var req mpls.MplsRouteAddDel
		a.request(t, 4+i, &req)
		p := req.MrRoute.MrPaths[0]
		if int(req.MrRoute.MrEos) != 1-i || int(p.NLabels) != i || i == 1 && (p.LabelStack[0].Label != 3 || p.LabelStack[0].TTL != 64) {
			t.Fatalf("implicit null: %+v", req)
		}
	}
}

func TestGovppSegmentPolicies(t *testing.T) {
	ctx := t.Context()
	c, a := transportFixture(t)
	v4 := netip.MustParsePrefix("192.0.2.0/24")
	v6 := netip.MustParsePrefix("2001:db8::/64")
	m := SegmentPolicy{BindingLabel: 17000, Labels: []uint32{16001, 16002}}
	v := SegmentPolicy{BindingSID: netip.MustParseAddr("2001:db8::9"), Source: netip.MustParseAddr("2001:db8::1"), SIDs: []netip.Addr{netip.MustParseAddr("2001:db8:1::1"), netip.MustParseAddr("2001:db8:2::1")}}
	for _, bad := range []SegmentPolicy{{BindingLabel: 17000, Labels: []uint32{3}}, {BindingLabel: 17000, Labels: make([]uint32, 17)}, {BindingSID: v.BindingSID, Source: v.Source, SIDs: []netip.Addr{v4.Addr()}}, {BindingSID: v.BindingSID, Source: v.Source, SIDs: make([]netip.Addr, 5)}} {
		if err := c.SetSegmentPolicy(ctx, bad, true); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	if c.SetSteering(ctx, v6, m, true) == nil || c.SetSteering(ctx, netip.MustParsePrefix("192.0.2.1/24"), v, true) == nil {
		t.Fatal("invalid steering accepted")
	}
	for i, add := range []bool{true, false} {
		if add {
			a.MockReply(&sm.SrMplsPolicyAddReply{})
			a.MockReply(&sr.SrPolicyAddV2Reply{})
		} else {
			a.MockReply(&sm.SrMplsPolicyDelReply{})
			a.MockReply(&sr.SrPolicyDelReply{})
		}
		for _, policy := range []SegmentPolicy{m, v} {
			if err := c.SetSegmentPolicy(ctx, policy, add); err != nil {
				t.Fatal(err)
			}
		}
		a.MockReply(&sm.SrMplsSteeringAddDelReply{})
		if err := c.SetSteering(ctx, v4, m, add); err != nil {
			t.Fatal(err)
		}
		var steer sm.SrMplsSteeringAddDel
		a.request(t, 5*i+2, &steer)
		if steer.IsDel == add || steer.Bsid != 17000 || steer.VPNLabel != ^uint32(0) {
			t.Fatal(steer)
		}
		for j, dst := range []netip.Prefix{v4, v6} {
			a.MockReply(&sr.SrSteeringAddDelReply{})
			if err := c.SetSteering(ctx, dst, v, add); err != nil {
				t.Fatal(err)
			}
			var req sr.SrSteeringAddDel
			a.request(t, 5*i+3+j, &req)
			want := st.SR_STEER_API_IPV4
			if j == 1 {
				want = st.SR_STEER_API_IPV6
			}
			if req.TrafficType != want || req.IsDel == add || req.BsidAddr != v.BindingSID.As16() || req.Prefix.String() != dst.String() {
				t.Fatal(req)
			}
		}
	}
	var labels sm.SrMplsPolicyAdd
	var sids sr.SrPolicyAddV2
	a.request(t, 0, &labels)
	a.request(t, 1, &sids)
	if !slices.Equal(labels.Segments, m.Labels) || !sids.IsEncap || sids.EncapSrc != v.Source.As16() || sids.Sids.NumSids != 2 || sids.Sids.Sids[0] != v.SIDs[0].As16() || sids.Sids.Sids[1] != v.SIDs[1].As16() {
		t.Fatalf("policy order: %+v %+v", labels, sids)
	}
	for i, behavior := range []string{"end", "end.dt4", "end.dt6"} {
		a.MockReply(&sr.SrLocalsidAddDelV2Reply{})
		if err := c.SetLocalSID(ctx, v.BindingSID, behavior, true); err != nil {
			t.Fatal(err)
		}
		var req sr.SrLocalsidAddDelV2
		a.request(t, 10+i, &req)
		if req.Localsid != v.BindingSID.As16() || req.IsDel || req.Behavior != []st.SrBehavior{st.SR_BEHAVIOR_API_END, st.SR_BEHAVIOR_API_DT4, st.SR_BEHAVIOR_API_DT6}[i] {
			t.Fatal(req)
		}
	}
}
