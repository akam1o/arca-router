package vpp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/akam1o/arca-router/pkg/config"
	it "github.com/akam1o/arca-router/pkg/vpp/binapi/interface_types"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/policer"
	pt "github.com/akam1o/arca-router/pkg/vpp/binapi/policer_types"
)

type OutputPolicies map[uint32]config.OutputPolicer

type PolicerClient interface {
	ChangePolicers(context.Context, OutputPolicies, OutputPolicies, bool) (func(context.Context) error, error)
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
func checkPolicers(ctx context.Context, api policer.RPCService, expected OutputPolicies, allowMissing bool) (OutputPolicies, error) {
	names := make(map[string]uint32, len(expected))
	for index := range expected {
		names[fmt.Sprintf("arca:out:%d", index)] = index
	}
	stream, err := api.PolicerDump(ctx, &policer.PolicerDump{})
	if err != nil {
		return nil, err
	}
	live := OutputPolicies{}
	var conflict error
	for {
		row, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		index, ok := names[row.Name]
		want := expected[index]
		got := pt.PolicerConfig{Cir: row.Cir, Eir: row.Eir, Cb: row.Cb, Eb: row.Eb, Type: row.Type, ColorAware: row.ColorAware, RateType: row.RateType, RoundType: row.RoundType, ConformAction: row.ConformAction, ExceedAction: row.ExceedAction, ViolateAction: row.ViolateAction}
		if !ok || got != policerInfo(want) {
			conflict = fmt.Errorf("unmanaged or changed VPP policer %q", row.Name)
			continue
		}
		delete(names, row.Name)
		live[index] = want
	}
	if conflict != nil {
		return nil, conflict
	}
	if !allowMissing && len(names) > 0 {
		return nil, fmt.Errorf("missing output policers: %v", slices.Sorted(maps.Keys(names)))
	}
	return live, nil
}

func (c *govppClient) ChangePolicers(ctx context.Context, old, next OutputPolicies, adopt bool) (func(context.Context) error, error) {
	return changePolicers(ctx, policer.NewServiceClient(c.conn), old, next, adopt)
}

func changePolicers(ctx context.Context, api policer.RPCService, old, next OutputPolicies, adopt bool) (func(context.Context) error, error) {
	for _, p := range next {
		if err := p.Validate(); err != nil {
			return nil, err
		}
	}
	expected := old
	adopt = adopt && len(old) == 0
	if adopt {
		expected = next
	}
	live, err := checkPolicers(ctx, api, expected, adopt)
	if err != nil {
		return nil, err
	}
	// Leave already attached policies alone: binding twice duplicates
	// VPP output processing. Undo only changes made by this transaction.
	indices := maps.Clone(live)
	maps.Copy(indices, next)
	var done []uint32
	undo := func(ctx context.Context) error {
		var result error
		for _, idx := range slices.Backward(done) {
			result = errors.Join(result, replacePolicer(ctx, api, idx, next[idx], live[idx]))
		}
		return result
	}
	for _, idx := range slices.Sorted(maps.Keys(indices)) {
		if next[idx] == live[idx] {
			continue
		}
		if err := replacePolicer(ctx, api, idx, live[idx], next[idx]); err != nil {
			restore, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			return nil, errors.Join(fmt.Errorf("policer on interface %d: %w", idx, err), undo(restore))
		}
		done = append(done, idx)
	}
	if len(done) == 0 {
		return nil, nil
	}
	return func(ctx context.Context) error {
		if _, err := checkPolicers(ctx, api, next, false); err != nil {
			return err
		}
		return undo(ctx)
	}, nil
}

func replacePolicer(ctx context.Context, api policer.RPCService, index uint32, old, next config.OutputPolicer) error {
	name := fmt.Sprintf("arca:out:%d", index)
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
			return err
		}
		if err := remove(ctx); err != nil {
			restore, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			return errors.Join(err, bind(restore, true))
		}
	}
	if next.PolicingRate != 0 {
		if err := create(ctx, next); err != nil {
			if old.PolicingRate == 0 {
				return err
			}
			restore, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			return errors.Join(err, create(restore, old))
		}
	}
	return nil
}
