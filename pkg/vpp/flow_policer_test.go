package vpp

import (
	"context"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/akam1o/arca-router/pkg/config"
	cl "github.com/akam1o/arca-router/pkg/vpp/binapi/classify"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/policer"
)

func (a *recordingAdapter) liveRate(k rateKey, foreign bool) {
	a.dump(&cl.PolicerClassifyDetails{SwIfIndex: 7, TableIndex: 10})
	a.MockReply(&cl.ClassifyTableInfoReply{TableID: 10, MatchNVectors: 3, ActiveSessions: 1, NextTableIndex: noTable, MissNextIndex: noTable, Mask: k.mask[:]})
	a.dump(&cl.ClassifySessionDetails{TableID: 10, HitNextIndex: 20, Match: k.match[:]})
	info := k.info()
	row := &policer.PolicerDetails{Name: k.name(7, 10), Cir: k.kbps, Cb: info.Cb, ConformAction: info.ConformAction}
	if foreign {
		row.Cb++
	}
	a.dump(row)
}

func TestGovppFlowRateRecovery(t *testing.T) {
	rate := config.FlowRate{Kbps: 64, Match: config.FilterTerm{Name: "feed", Destination: "192.0.2.0/24"}}
	k, err := rateMatch(rate)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	c, a := transportFixture(t)
	a.liveRate(k, true)
	if undo, err := c.SetFlowRates(ctx, 7, nil); undo != nil || err == nil || !strings.Contains(err.Error(), "foreign") {
		t.Fatalf("modified policer accepted: %v", err)
	}
	a.liveRate(k, false)
	if undo, err := c.SetFlowRates(ctx, 7, []config.FlowRate{rate}); undo != nil || err != nil {
		t.Fatalf("adopt: %v", err)
	}
	a.liveRate(k, false)
	a.MockReply(&cl.ClassifyAddDelTableReply{NewTableIndex: 11})
	a.MockReply(&policer.PolicerAddReply{PolicerIndex: 21})
	a.MockReply(&cl.ClassifyAddDelSessionReply{})
	a.MockReply(&cl.PolicerClassifySetInterfaceReply{})
	a.MockReply(&cl.PolicerClassifySetInterfaceReply{})
	// First read misses the attachment, but the cleanup check sees it.
	a.dump(&cl.PolicerClassifyDetails{SwIfIndex: 8, TableIndex: 11})
	a.dump(&cl.PolicerClassifyDetails{SwIfIndex: 7, TableIndex: 11})
	a.MockReply(&cl.PolicerClassifySetInterfaceReply{})
	a.MockReply(&cl.PolicerClassifySetInterfaceReply{})
	a.MockReply(&cl.ClassifyAddDelTableReply{})
	a.MockReply(&policer.PolicerDelReply{})
	rate.Kbps = 8000
	if undo, err := c.SetFlowRates(ctx, 7, []config.FlowRate{rate}); undo != nil || err == nil || !strings.Contains(err.Error(), "binding mismatch") {
		t.Fatalf("read-back: %v", err)
	}
	var add policer.PolicerAdd
	a.request(t, 22, &add)
	if add.Infos.Cir != 8000 || add.Infos.Cb != 10000 {
		t.Fatal(add)
	}
	for i, n := range []int{24, 25, 30, 31} {
		var bind cl.PolicerClassifySetInterface
		a.request(t, n, &bind)
		if bind.SwIfIndex != 7 || bind.IP4TableIndex != []uint32{10, 11, 11, 10}[i] || bind.IsAdd != (i%2 == 1) || bind.IP6TableIndex != noTable || bind.L2TableIndex != noTable {
			t.Fatalf("request %d: %+v", n, bind)
		}
	}
	var del policer.PolicerDel
	a.request(t, 33, &del)
	if del.PolicerIndex != 21 {
		t.Fatal(del)
	}
}

func TestGovppFlowRateUndo(t *testing.T) {
	ctx := t.Context()
	c, a := transportFixture(t)
	rate := config.FlowRate{Kbps: 64, Match: config.FilterTerm{Name: "feed", Destination: "192.0.2.0/24"}}
	k, err := rateMatch(rate)
	if err != nil {
		t.Fatal(err)
	}
	a.dump()
	a.MockReply(&cl.ClassifyAddDelTableReply{NewTableIndex: 10})
	a.MockReply(&policer.PolicerAddReply{PolicerIndex: 20})
	a.MockReply(&cl.ClassifyAddDelSessionReply{})
	a.MockReply(&cl.PolicerClassifySetInterfaceReply{})
	a.dump(&cl.PolicerClassifyDetails{SwIfIndex: 7, TableIndex: 10})
	undo, err := c.SetFlowRates(ctx, 7, []config.FlowRate{rate})
	if err != nil || undo == nil {
		t.Fatalf("install: %v", err)
	}
	a.liveRate(k, false)
	a.MockReply(&cl.PolicerClassifySetInterfaceReply{})
	a.MockReply(&cl.ClassifyAddDelTableReply{})
	a.MockReply(&policer.PolicerDelReply{})
	if err := undo(ctx); err != nil {
		t.Fatal(err)
	}
	var detach cl.PolicerClassifySetInterface
	a.request(t, 15, &detach)
	if detach.IsAdd || detach.IP4TableIndex != 10 {
		t.Fatal(detach)
	}
}

func TestFlowRatePacketMatch(t *testing.T) {
	k, err := rateMatch(config.FlowRate{Kbps: 64, Match: config.FilterTerm{Name: "feed", Source: "192.0.2.0/24", Destination: "203.0.113.3/32", Protocol: "udp", DestinationPort: "443"}})
	if err != nil {
		t.Fatal(err)
	}
	packet, err := hex.DecodeString("0001020304051011121314150800450000220000400040110000c000020acb007103123401bb000e0000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	matches := func(b []byte) bool {
		for i, m := range k.mask {
			if b[i]&m != k.match[i] {
				return false
			}
		}
		return true
	}
	if !matches(packet) {
		t.Fatal("missed UDP datagram")
	}
	for _, offset := range []int{12, 14, 21, 23, 26, 33, 37} {
		other := slices.Clone(packet)
		other[offset] ^= 1
		if matches(other) {
			t.Errorf("widened classifier at byte %d", offset)
		}
	}
	packet[29]++
	if !matches(packet) {
		t.Fatal("source host bits were matched")
	}
}

type stagedClassifier struct {
	cl.RPCService
	tables  []uint32
	deleted []uint32
}

func (s *stagedClassifier) ClassifyAddDelTable(_ context.Context, r *cl.ClassifyAddDelTable) (*cl.ClassifyAddDelTableReply, error) {
	if !r.IsAdd {
		s.deleted = append(s.deleted, r.TableIndex)
		return &cl.ClassifyAddDelTableReply{}, nil
	}
	s.tables = append(s.tables, r.NextTableIndex)
	return &cl.ClassifyAddDelTableReply{NewTableIndex: uint32(len(s.tables))}, nil
}

func (s *stagedClassifier) ClassifyAddDelSession(_ context.Context, r *cl.ClassifyAddDelSession) (*cl.ClassifyAddDelSessionReply, error) {
	if r.TableIndex == 2 {
		return nil, errors.New("session rejected")
	}
	return &cl.ClassifyAddDelSessionReply{}, nil
}

type stagedPolicers struct {
	policer.RPCService
	added   uint32
	deleted []uint32
}

func (s *stagedPolicers) PolicerAdd(context.Context, *policer.PolicerAdd) (*policer.PolicerAddReply, error) {
	s.added++
	return &policer.PolicerAddReply{PolicerIndex: 10 + s.added}, nil
}
func (s *stagedPolicers) PolicerDel(_ context.Context, r *policer.PolicerDel) (*policer.PolicerDelReply, error) {
	s.deleted = append(s.deleted, r.PolicerIndex)
	return &policer.PolicerDelReply{}, nil
}

func TestFlowRateStageFailure(t *testing.T) {
	c, p := &stagedClassifier{}, &stagedPolicers{}
	a := rateAPI{c, p}
	_, err := a.stage(t.Context(), 1, []rateKey{{kbps: 64}, {kbps: 256}})
	if err == nil || !slices.Equal(c.tables, []uint32{noTable, 1}) || !slices.Equal(c.deleted, []uint32{2, 1}) || !slices.Equal(p.deleted, []uint32{12, 11}) {
		t.Fatalf("partial chain not retired head first: %v %+v %+v", err, c, p)
	}
}
