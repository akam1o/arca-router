package vpp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"

	vppif "github.com/akam1o/arca-router/pkg/vpp/binapi/interface"
	it "github.com/akam1o/arca-router/pkg/vpp/binapi/interface_types"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/l2"
)

// AccessVLAN identifies an exact-match service on a physical trunk. A nonzero
// inner tag selects 802.1ad outside and 802.1Q inside.
type AccessVLAN struct {
	Parent       uint32
	Outer, Inner uint16
}

type VLANClient interface {
	FindAccessVLAN(context.Context, AccessVLAN, string) (uint32, error)
	CreateAccessVLAN(context.Context, AccessVLAN, string) (uint32, error)
	EnableAccessVLAN(context.Context, uint32, AccessVLAN) error
	FlushAccessVLAN(context.Context, uint32) error
	DeleteAccessVLAN(context.Context, uint32) error
}

func (v AccessVLAN) request() *vppif.CreateSubif {
	req := &vppif.CreateSubif{
		SwIfIndex: it.InterfaceIndex(v.Parent), SubID: uint32(v.Outer),
		OuterVlanID: v.Outer, InnerVlanID: v.Inner,
		SubIfFlags: it.SUB_IF_API_FLAG_ONE_TAG | it.SUB_IF_API_FLAG_EXACT_MATCH,
	}
	if v.Inner != 0 {
		req.SubID = uint32(v.Outer)<<12 | uint32(v.Inner)
		req.SubIfFlags = it.SUB_IF_API_FLAG_TWO_TAGS | it.SUB_IF_API_FLAG_DOT1AD | it.SUB_IF_API_FLAG_EXACT_MATCH
	}
	return req
}

// VPP's l2_vtr_op_t is a raw u32 in the binary API. The inverse rewrite
// on egress is derived from the subinterface's exact tag match.
func (v AccessVLAN) rewrite() uint32 {
	const popOne, popTwo = 3, 4
	if v.Inner != 0 {
		return popTwo
	}
	return popOne
}

func (c *govppClient) FindAccessVLAN(ctx context.Context, v AccessVLAN, owner string) (uint32, error) {
	return c.findVLAN(ctx, v, owner, v.rewrite())
}

func (c *govppClient) FindRoutedVLAN(ctx context.Context, v AccessVLAN, owner string) (uint32, error) {
	return c.findVLAN(ctx, v, owner, 0)
}

func (c *govppClient) findVLAN(ctx context.Context, v AccessVLAN, owner string, rewrite uint32) (uint32, error) {
	dump, err := vppif.NewServiceClient(c.conn).SwInterfaceDump(ctx, &vppif.SwInterfaceDump{SwIfIndex: math.MaxUint32})
	if err != nil {
		return 0, err
	}
	req := v.request()
	var idx uint32
	for {
		row, err := dump.Recv()
		if err == io.EOF {
			return idx, nil
		}
		if err != nil {
			return 0, err
		}
		if row.Type != it.IF_API_TYPE_SUB || row.SupSwIfIndex != v.Parent || row.SubID != req.SubID {
			continue
		}
		if row.Tag != owner || row.SubOuterVlanID != v.Outer || row.SubInnerVlanID != v.Inner ||
			row.SubIfFlags != req.SubIfFlags || row.VtrOp != rewrite || row.Flags&it.IF_STATUS_API_FLAG_ADMIN_UP == 0 {
			return 0, fmt.Errorf("conflicting VLAN subinterface %s (tags %d/%d, flags %v, rewrite %d)", row.InterfaceName, row.SubOuterVlanID, row.SubInnerVlanID, row.SubIfFlags, row.VtrOp)
		}
		idx = uint32(row.SwIfIndex)
	}
}

func (c *govppClient) CreateAccessVLAN(ctx context.Context, v AccessVLAN, owner string) (uint32, error) {
	if v.Parent == 0 || v.Outer == 0 || v.Outer > 4094 || v.Inner > 4094 || owner == "" {
		return 0, fmt.Errorf("invalid VLAN subinterface %+v", v)
	}
	reply, err := vppif.NewServiceClient(c.conn).CreateSubif(ctx, v.request())
	if err != nil {
		return 0, err
	}
	idx := uint32(reply.SwIfIndex)
	if err := c.setInterfaceTag(ctx, idx, owner); err != nil {
		return 0, errors.Join(err, c.DeleteAccessVLAN(context.WithoutCancel(ctx), idx))
	}
	return idx, nil
}

func (c *govppClient) EnableAccessVLAN(ctx context.Context, idx uint32, v AccessVLAN) error {
	_, err := l2.NewServiceClient(c.conn).L2InterfaceVlanTagRewrite(ctx, &l2.L2InterfaceVlanTagRewrite{
		SwIfIndex: it.InterfaceIndex(idx), VtrOp: v.rewrite(),
	})
	if err != nil {
		return err
	}
	return c.SetInterfaceUp(ctx, idx)
}

func (c *govppClient) DeleteAccessVLAN(ctx context.Context, idx uint32) error {
	_, err := vppif.NewServiceClient(c.conn).DeleteSubif(ctx, &vppif.DeleteSubif{SwIfIndex: it.InterfaceIndex(idx)})
	return err
}

func (c *govppClient) FlushAccessVLAN(ctx context.Context, idx uint32) error {
	_, err := l2.NewServiceClient(c.conn).L2fibFlushInt(ctx, &l2.L2fibFlushInt{SwIfIndex: it.InterfaceIndex(idx)})
	return err
}
