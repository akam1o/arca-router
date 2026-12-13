package vpp

import (
	"context"
	"encoding/hex"
	"errors"
	"slices"
	"testing"

	"github.com/akam1o/arca-router/pkg/config"
	cl "github.com/akam1o/arca-router/pkg/vpp/binapi/classify"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/policer"
)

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
