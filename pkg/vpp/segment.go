package vpp

import (
	"context"
	"fmt"
	"net/netip"

	"github.com/akam1o/arca-router/pkg/vpp/binapi/fib_types"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/ip_types"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/mpls"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/sr"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/sr_mpls"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/sr_types"
)

// SegmentClient programs explicit paths in the default table.
type SegmentClient interface {
	SetSegmentLabel(context.Context, SegmentLabel, bool) error
	SetLocalSID(context.Context, netip.Addr, string, bool) error
	SetSegmentPolicy(context.Context, SegmentPolicy, bool) error
	SetSteering(context.Context, netip.Prefix, SegmentPolicy, bool) error
}

type SegmentLabel struct {
	Label, Interface, OutLabel uint32
	NextHop                    netip.Addr // absent for bottom-of-stack IPv4 lookup
}

type SegmentPolicy struct {
	BindingLabel       uint32
	Labels             []uint32
	BindingSID, Source netip.Addr
	SIDs               []netip.Addr
}

func (c *govppClient) SetSegmentLabel(ctx context.Context, l SegmentLabel, add bool) error {
	if c.conn == nil || !validVPNLabel(l.Label) {
		return fmt.Errorf("invalid local segment label %d", l.Label)
	}
	path := fib_types.FibPath{Weight: 1, SwIfIndex: ^uint32(0)}
	route := mpls.MplsRoute{MrLabel: l.Label, MrEos: 1}
	if l.NextHop.IsValid() {
		if !l.NextHop.Is4() || !l.NextHop.IsGlobalUnicast() || l.Interface == 0 || (l.OutLabel != 3 && !validVPNLabel(l.OutLabel)) {
			return fmt.Errorf("invalid segment adjacency %+v", l)
		}
		route.MrEos = 0
		path.SwIfIndex = l.Interface
		path.Nh.Address.SetIP4(l.NextHop.As4())
		// Implicit null must be explicit: an empty stack drops non-EOS packets.
		path.NLabels = 1
		path.LabelStack[0] = fib_types.FibMplsLabel{Label: l.OutLabel, TTL: 64}
	}
	route.MrPaths = []fib_types.FibPath{path}
	_, err := mpls.NewServiceClient(c.conn).MplsRouteAddDel(ctx, &mpls.MplsRouteAddDel{MrIsAdd: add, MrIsMultipath: true, MrRoute: route})
	return err
}

func segmentAddress(a netip.Addr) bool {
	return a.Is6() && !a.Is4In6() && a.IsGlobalUnicast() && a.Zone() == ""
}

func (c *govppClient) SetLocalSID(ctx context.Context, sid netip.Addr, behavior string, add bool) error {
	if c.conn == nil || !segmentAddress(sid) {
		return fmt.Errorf("invalid local SID %s", sid)
	}
	req := &sr.SrLocalsidAddDelV2{IsDel: !add, Localsid: sid.As16()}
	switch behavior {
	case "end":
		req.Behavior = sr_types.SR_BEHAVIOR_API_END
	case "end.dt6":
		req.Behavior = sr_types.SR_BEHAVIOR_API_DT6
	case "end.dt4":
		req.Behavior = sr_types.SR_BEHAVIOR_API_DT4
	default:
		return fmt.Errorf("unsupported SID behavior %q", behavior)
	}
	_, err := sr.NewServiceClient(c.conn).SrLocalsidAddDelV2(ctx, req)
	return err
}

func (c *govppClient) SetSegmentPolicy(ctx context.Context, p SegmentPolicy, add bool) error {
	if c.conn == nil {
		return fmt.Errorf("VPP disconnected")
	}
	if p.BindingLabel != 0 {
		if !validVPNLabel(p.BindingLabel) || len(p.Labels) == 0 || len(p.Labels) > 16 || p.BindingSID.IsValid() {
			return fmt.Errorf("invalid SR-MPLS policy")
		}
		for _, label := range p.Labels {
			if !validVPNLabel(label) {
				return fmt.Errorf("invalid segment %d", label)
			}
		}
		m := sr_mpls.NewServiceClient(c.conn)
		if !add {
			_, err := m.SrMplsPolicyDel(ctx, &sr_mpls.SrMplsPolicyDel{Bsid: p.BindingLabel})
			return err
		}
		_, err := m.SrMplsPolicyAdd(ctx, &sr_mpls.SrMplsPolicyAdd{Bsid: p.BindingLabel, Weight: 1, Segments: p.Labels})
		return err
	}
	if !segmentAddress(p.BindingSID) || !segmentAddress(p.Source) || len(p.SIDs) == 0 || len(p.SIDs) > 16 {
		return fmt.Errorf("invalid SRv6 policy")
	}
	v := sr.NewServiceClient(c.conn)
	if !add {
		_, err := v.SrPolicyDel(ctx, &sr.SrPolicyDel{BsidAddr: p.BindingSID.As16(), SrPolicyIndex: ^uint32(0)})
		return err
	}
	list := sr.Srv6SidList{Weight: 1, NumSids: uint8(len(p.SIDs))}
	for i, a := range p.SIDs {
		if !segmentAddress(a) {
			return fmt.Errorf("invalid SID %s", a)
		}
		list.Sids[i] = a.As16()
	}
	_, err := v.SrPolicyAddV2(ctx, &sr.SrPolicyAddV2{BsidAddr: p.BindingSID.As16(), EncapSrc: p.Source.As16(), Weight: 1, IsEncap: true, Sids: list})
	return err
}

func (c *govppClient) SetSteering(ctx context.Context, dst netip.Prefix, p SegmentPolicy, add bool) error {
	if c.conn == nil || !dst.IsValid() || dst != dst.Masked() || dst.Addr().Is4In6() {
		return fmt.Errorf("invalid steering prefix %s", dst)
	}
	prefix, err := ip_types.ParsePrefix(dst.String())
	if err != nil {
		return err
	}
	if validVPNLabel(p.BindingLabel) && dst.Addr().Is4() {
		_, err = sr_mpls.NewServiceClient(c.conn).SrMplsSteeringAddDel(ctx, &sr_mpls.SrMplsSteeringAddDel{
			IsDel: !add, Prefix: prefix, Bsid: p.BindingLabel, VPNLabel: ^uint32(0),
		})
		return err
	}
	if p.BindingLabel != 0 || !segmentAddress(p.BindingSID) {
		return fmt.Errorf("invalid steering binding for %s", dst)
	}
	traffic := sr_types.SR_STEER_API_IPV6
	if dst.Addr().Is4() {
		traffic = sr_types.SR_STEER_API_IPV4
	}
	_, err = sr.NewServiceClient(c.conn).SrSteeringAddDel(ctx, &sr.SrSteeringAddDel{
		IsDel: !add, Prefix: prefix, BsidAddr: p.BindingSID.As16(), SrPolicyIndex: ^uint32(0), TrafficType: traffic,
	})
	return err
}
