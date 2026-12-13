package vpp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"

	"github.com/akam1o/arca-router/pkg/vpp/binapi/bond"
	vppif "github.com/akam1o/arca-router/pkg/vpp/binapi/interface"
	it "github.com/akam1o/arca-router/pkg/vpp/binapi/interface_types"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/lacp"
)

type LACPClient interface {
	EnsureLACP(context.Context, uint32, []uint32) (uint32, bool, error)
	DeleteLACP(context.Context, uint32) error
	LACPState(context.Context) (map[uint32]string, error)
}

func (c *govppClient) EnsureLACP(ctx context.Context, id uint32, members []uint32) (uint32, bool, error) {
	svc := bond.NewServiceClient(c.conn)
	tag := fmt.Sprintf("arca:ae%d", id)
	dump, err := svc.SwBondInterfaceDump(ctx, &bond.SwBondInterfaceDump{SwIfIndex: math.MaxUint32})
	if err != nil {
		return 0, false, err
	}
	var idx uint32
	for {
		row, err := dump.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, false, err
		}
		if row.ID != id {
			continue
		}
		if row.Mode != bond.BOND_API_MODE_LACP || row.Lb != bond.BOND_API_LB_ALGO_L34 {
			return 0, false, fmt.Errorf("incompatible existing bond %d", id)
		}
		idx = uint32(row.SwIfIndex)
	}
	if idx != 0 {
		info, err := vppif.NewServiceClient(c.conn).SwInterfaceDump(ctx, &vppif.SwInterfaceDump{SwIfIndex: it.InterfaceIndex(idx)})
		if err != nil {
			return 0, false, err
		}
		row, err := info.Recv()
		if err != nil {
			return 0, false, err
		}
		if _, err = info.Recv(); err != io.EOF || row.Tag != tag {
			return 0, false, fmt.Errorf("cannot verify ownership of bond %d", id)
		}
		list, err := svc.SwMemberInterfaceDump(ctx, &bond.SwMemberInterfaceDump{SwIfIndex: it.InterfaceIndex(idx)})
		if err != nil {
			return 0, false, err
		}
		var got []uint32
		for {
			m, err := list.Recv()
			if err == io.EOF {
				break
			}
			if err != nil {
				return 0, false, err
			}
			if m.IsPassive || m.IsLongTimeout {
				return 0, false, fmt.Errorf("unexpected LACP settings on %s", m.InterfaceName)
			}
			got = append(got, uint32(m.SwIfIndex))
		}
		slices.Sort(got)
		if !slices.Equal(got, members) {
			return 0, false, fmt.Errorf("bond %d member mismatch", id)
		}
		return idx, false, c.SetInterfaceUp(ctx, idx)
	}
	reply, err := svc.BondCreate2(ctx, &bond.BondCreate2{ID: id, Mode: bond.BOND_API_MODE_LACP, Lb: bond.BOND_API_LB_ALGO_L34})
	if err != nil {
		return 0, false, err
	}
	idx = uint32(reply.SwIfIndex)
	err = c.setInterfaceTag(ctx, idx, tag)
	for _, member := range members {
		if err != nil {
			break
		}
		_, err = svc.BondAddMember(ctx, &bond.BondAddMember{BondSwIfIndex: reply.SwIfIndex, SwIfIndex: it.InterfaceIndex(member)})
	}
	if err == nil {
		err = c.SetInterfaceUp(ctx, idx)
	}
	if err != nil {
		return 0, false, errors.Join(err, c.DeleteLACP(context.WithoutCancel(ctx), idx))
	}
	return idx, true, nil
}

func (c *govppClient) DeleteLACP(ctx context.Context, idx uint32) error {
	_, err := bond.NewServiceClient(c.conn).BondDelete(ctx, &bond.BondDelete{SwIfIndex: it.InterfaceIndex(idx)})
	return err
}

func (c *govppClient) LACPState(ctx context.Context) (map[uint32]string, error) {
	stream, err := lacp.NewServiceClient(c.conn).SwInterfaceLacpDump(ctx, &lacp.SwInterfaceLacpDump{})
	if err != nil {
		return nil, err
	}
	result := map[uint32]string{}
	for {
		row, err := stream.Recv()
		if err == io.EOF {
			return result, nil
		}
		if err != nil {
			return nil, err
		}
		// IEEE 802.1AX actor state: synchronized, collecting, distributing.
		state := "negotiating"
		if row.ActorState&0x38 == 0x38 && row.PartnerState&0x38 == 0x38 {
			state = "distributing"
		}
		result[uint32(row.SwIfIndex)] = state
	}
}
