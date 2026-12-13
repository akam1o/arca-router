package vpp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/akam1o/arca-router/pkg/config"
	it "github.com/akam1o/arca-router/pkg/vpp/binapi/interface_types"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/policer"
	pt "github.com/akam1o/arca-router/pkg/vpp/binapi/policer_types"
)

type PolicerClient interface {
	ChangePolicer(context.Context, uint32, config.OutputPolicer, config.OutputPolicer, bool) (bool, error)
}

func policerInfo(p config.OutputPolicer) pt.PolicerConfig {
	info := pt.PolicerConfig{Cir: uint32(p.PolicingRate / 1000), Cb: p.BurstSize, ConformAction: pt.Sse2QosAction{Type: pt.SSE2_QOS_ACTION_API_TRANSMIT}}
	if p.MarkDSCP != "" {
		dscp, _ := strconv.ParseUint(p.MarkDSCP, 10, 6)
		info.ConformAction = pt.Sse2QosAction{Type: pt.SSE2_QOS_ACTION_API_MARK_AND_TRANSMIT, Dscp: uint8(dscp)}
	}
	return info
}

// The API exposes policers but not a dump of output attachments. Require
// exclusive use rather than replacing an unknown interface's policer.
func (c *govppClient) ChangePolicer(ctx context.Context, index uint32, old, next config.OutputPolicer, adopt bool) (bool, error) {
	if err := next.Validate(); err != nil {
		return false, err
	}
	api := policer.NewServiceClient(c.conn)
	name := fmt.Sprintf("arca:out:%d", index)
	stream, err := api.PolicerDump(ctx, &policer.PolicerDump{})
	if err != nil {
		return false, err
	}
	row, err := stream.Recv()
	if err != nil && err != io.EOF {
		return false, err
	}
	if row != nil {
		if _, end := stream.Recv(); end != io.EOF {
			return false, fmt.Errorf("expected exclusive use of VPP policers, dump end: %v", end)
		}
		want := old
		if adopt && old.PolicingRate == 0 {
			want = next
		}
		got := pt.PolicerConfig{Cir: row.Cir, Eir: row.Eir, Cb: row.Cb, Eb: row.Eb, Type: row.Type, ColorAware: row.ColorAware, RateType: row.RateType, RoundType: row.RoundType, ConformAction: row.ConformAction, ExceedAction: row.ExceedAction, ViolateAction: row.ViolateAction}
		if want.PolicingRate == 0 || row.Name != name || got != policerInfo(want) {
			return false, fmt.Errorf("unmanaged or changed VPP policer %q", row.Name)
		}
		if adopt && old.PolicingRate == 0 {
			// Reapplying a live attachment increments VPP's feature refcount.
			// A later detach would leave a stale output feature behind.
			return false, nil
		}
	} else if old.PolicingRate != 0 {
		return false, errors.New("expected output policer missing")
	}
	bind := func(ctx context.Context, on bool) error {
		_, err := api.PolicerOutput(ctx, &policer.PolicerOutput{Name: name, SwIfIndex: it.InterfaceIndex(index), Apply: on})
		return err
	}
	remove := func(ctx context.Context) error {
		_, err := api.PolicerAddDel(ctx, &policer.PolicerAddDel{Name: name, IsAdd: false})
		return err
	}
	create := func(ctx context.Context, p config.OutputPolicer) error {
		_, err := api.PolicerAdd(ctx, &policer.PolicerAdd{Name: name, Infos: policerInfo(p)})
		if err != nil {
			return err
		}
		if err := bind(ctx, true); err != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			return errors.Join(err, remove(cleanup))
		}
		return nil
	}
	if old.PolicingRate != 0 {
		if err := bind(ctx, false); err != nil {
			return false, err
		}
		if err := remove(ctx); err != nil {
			restore, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			return false, errors.Join(err, bind(restore, true))
		}
	}
	if next.PolicingRate != 0 {
		if err := create(ctx, next); err != nil {
			if old.PolicingRate == 0 {
				return false, err
			}
			restore, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			return false, errors.Join(err, create(restore, old))
		}
	}
	return true, nil
}
