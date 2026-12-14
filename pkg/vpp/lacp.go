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
	EnsureLACP(context.Context, uint32, []uint32, bool) (uint32, bool, error)
	CheckLACP(context.Context, uint32, []uint32, bool) (uint32, error)
	AttachLACP(context.Context, uint32, uint32, bool) error
	DetachLACP(context.Context, uint32) error
	DeleteLACP(context.Context, uint32) error
	LACPState(context.Context) (map[uint32]string, error)
}

func (c *govppClient) CheckLACP(ctx context.Context, id uint32, members []uint32, passive bool) (uint32, error) {
	svc := bond.NewServiceClient(c.conn)
	tag := fmt.Sprintf("arca:ae%d", id)
	dump, err := svc.SwBondInterfaceDump(ctx, &bond.SwBondInterfaceDump{SwIfIndex: math.MaxUint32})
	if err != nil {
		return 0, err
	}
	var idx uint32
	for {
		row, err := dump.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, err
		}
		if row.ID != id {
			continue
		}
		if row.Mode != bond.BOND_API_MODE_LACP || row.Lb != bond.BOND_API_LB_ALGO_L34 {
			return 0, fmt.Errorf("incompatible existing bond %d", id)
		}
		idx = uint32(row.SwIfIndex)
	}
	if idx != 0 {
		info, err := vppif.NewServiceClient(c.conn).SwInterfaceDump(ctx, &vppif.SwInterfaceDump{SwIfIndex: it.InterfaceIndex(idx)})
		if err != nil {
			return 0, err
		}
		row, err := info.Recv()
		if err != nil {
			return 0, err
		}
		if _, err = info.Recv(); err != io.EOF || row.Tag != tag {
			return 0, fmt.Errorf("cannot verify ownership of bond %d", id)
		}
		list, err := svc.SwMemberInterfaceDump(ctx, &bond.SwMemberInterfaceDump{SwIfIndex: it.InterfaceIndex(idx)})
		if err != nil {
			return 0, err
		}
		var got []uint32
		for {
			m, err := list.Recv()
			if err == io.EOF {
				break
			}
			if err != nil {
				return 0, err
			}
			if m.IsPassive != passive || m.IsLongTimeout {
				return 0, fmt.Errorf("unexpected LACP settings on %s", m.InterfaceName)
			}
			got = append(got, uint32(m.SwIfIndex))
		}
		slices.Sort(got)
		if !slices.Equal(got, members) {
			return 0, fmt.Errorf("bond %d member mismatch", id)
		}
	}
	return idx, nil
}

func (c *govppClient) AttachLACP(ctx context.Context, idx, member uint32, passive bool) error {
	_, err := bond.NewServiceClient(c.conn).BondAddMember(ctx, &bond.BondAddMember{
		BondSwIfIndex: it.InterfaceIndex(idx), SwIfIndex: it.InterfaceIndex(member), IsPassive: passive,
	})
	return err
}

func (c *govppClient) DetachLACP(ctx context.Context, member uint32) error {
	_, err := bond.NewServiceClient(c.conn).BondDetachMember(ctx, &bond.BondDetachMember{SwIfIndex: it.InterfaceIndex(member)})
	return err
}

func (c *govppClient) EnsureLACP(ctx context.Context, id uint32, members []uint32, passive bool) (uint32, bool, error) {
	return c.ensureLACP(ctx, id, members, passive, [6]byte{})
}

// EnsureSegmentLACP gives both PEs the same actor system ID. Check it on
// adoption as changing it on a live bond would renegotiate all members.
func (c *govppClient) EnsureSegmentLACP(ctx context.Context, id uint32, members []uint32, passive bool, system [6]byte) (uint32, bool, error) {
	if system == [6]byte{} || system[0]&1 != 0 {
		return 0, false, fmt.Errorf("invalid Ethernet segment system MAC")
	}
	return c.ensureLACP(ctx, id, members, passive, system)
}

func (c *govppClient) ensureLACP(ctx context.Context, id uint32, members []uint32, passive bool, system [6]byte) (uint32, bool, error) {
	idx, err := c.CheckLACP(ctx, id, members, passive)
	if err != nil {
		return 0, false, err
	}
	if idx != 0 {
		if system != [6]byte{} {
			iface, err := c.GetInterface(ctx, idx)
			if err != nil {
				return 0, false, err
			}
			if !slices.Equal([]byte(iface.MAC), system[:]) {
				return 0, false, fmt.Errorf("bond %d has a different actor system MAC", id)
			}
		}
		return idx, false, c.SetInterfaceUp(ctx, idx)
	}
	svc := bond.NewServiceClient(c.conn)
	reply, err := svc.BondCreate2(ctx, &bond.BondCreate2{
		ID: id, Mode: bond.BOND_API_MODE_LACP, Lb: bond.BOND_API_LB_ALGO_L34,
		UseCustomMac: system != [6]byte{}, MacAddress: system,
	})
	if err != nil {
		return 0, false, err
	}
	idx = uint32(reply.SwIfIndex)
	err = c.setInterfaceTag(ctx, idx, fmt.Sprintf("arca:ae%d", id))
	for _, member := range members {
		if err != nil {
			break
		}
		err = c.AttachLACP(ctx, idx, member, passive)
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
		if row.ActorState&1 == 0 && row.PartnerState&1 == 0 {
			state = "passive-wait"
		}
		if row.ActorState&0x38 == 0x38 && row.PartnerState&0x38 == 0x38 {
			state = "distributing"
		}
		result[uint32(row.SwIfIndex)] = state
	}
}
