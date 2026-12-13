package vpp

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"time"

	"github.com/akam1o/arca-router/pkg/config"
	cl "github.com/akam1o/arca-router/pkg/vpp/binapi/classify"
	it "github.com/akam1o/arca-router/pkg/vpp/binapi/interface_types"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/policer"
	pt "github.com/akam1o/arca-router/pkg/vpp/binapi/policer_types"
)

type FlowPolicerClient interface {
	SetFlowRates(context.Context, uint32, []config.FlowRate) (func(context.Context) error, error)
}

// ip4-policer-classify reads b->data, including the Ethernet header.
// The binding validator restricts this path to untagged Ethernet.
type rateKey struct {
	mask, match [48]byte
	kbps        uint32
}

func rateMatch(r config.FlowRate) (rateKey, error) {
	k := rateKey{kbps: r.Kbps}
	t := r.Match
	t.Action = "discard"
	if err := t.Validate("inet"); err != nil {
		return k, err
	}
	if r.Kbps < 64 || r.Kbps > 100_000_000 || t.Destination == "" || t.SourcePort != "" {
		return k, fmt.Errorf("unsupported IPv4 FlowSpec rate or match")
	}
	binary.BigEndian.PutUint16(k.mask[12:], 0xffff)
	binary.BigEndian.PutUint16(k.match[12:], 0x0800)
	for i, s := range []string{t.Source, t.Destination} {
		if s == "" {
			continue
		}
		p, err := netip.ParsePrefix(s)
		if err != nil || p.Bits() == 0 {
			return k, fmt.Errorf("invalid FlowSpec prefix %q", s)
		}
		offset := 26 + i*4
		copy(k.mask[offset:], net.CIDRMask(p.Bits(), 32))
		copy(k.match[offset:], p.Addr().AsSlice())
	}
	if t.Protocol != "" {
		k.mask[23] = 255
		k.match[23] = map[string]byte{"icmp": 1, "tcp": 6, "udp": 17}[t.Protocol]
	}
	if t.DestinationPort != "" {
		// Fixed L4 offset only applies to an IPv4 header without options
		// and fragment offset zero. Never match payload bytes as ports.
		k.mask[14], k.match[14] = 255, 0x45
		binary.BigEndian.PutUint16(k.mask[20:], 0x1fff)
		port, _ := strconv.ParseUint(t.DestinationPort, 10, 16)
		binary.BigEndian.PutUint16(k.mask[36:], 0xffff)
		binary.BigEndian.PutUint16(k.match[36:], uint16(port))
	}
	return k, nil
}

func (k rateKey) info() pt.PolicerConfig {
	// Ten milliseconds of traffic, with space for at least one frame.
	return policerInfo(config.OutputPolicer{PolicingRate: uint64(k.kbps) * 1000, BurstSize: max(2048, uint64(k.kbps)*10/8)})
}

func (k rateKey) name(idx, table uint32) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%x:%x:%d", k.mask, k.match, k.kbps)))
	return fmt.Sprintf("arca:fs:%d:%d:%x", idx, table, sum[:12])
}

type rateAPI struct {
	cl.RPCService
	pol policer.RPCService
}
type rateEntry struct {
	rateKey
	table, id uint32
}

const noTable = math.MaxUint32

// In 26.10 the dump walks the vector starting at the supplied index.
// Start at zero (the vector base), then select the actual interface.
func (a rateAPI) binding(ctx context.Context, idx uint32) (uint32, error) {
	stream, err := a.PolicerClassifyDump(ctx, &cl.PolicerClassifyDump{Type: cl.POLICER_CLASSIFY_API_TABLE_IP4, SwIfIndex: 0})
	if err != nil {
		return 0, err
	}
	table := uint32(noTable)
	for {
		row, err := stream.Recv()
		if err == io.EOF {
			return table, nil
		}
		if err != nil {
			return 0, err
		}
		if uint32(row.SwIfIndex) == idx {
			table = row.TableIndex
		}
	}
}

// Verify every link before changing an existing attachment, including
// after daemon restart. Neither a name prefix nor an index alone is ownership.
func (a rateAPI) live(ctx context.Context, idx uint32) ([]rateEntry, error) {
	table, err := a.binding(ctx, idx)
	if err != nil {
		return nil, err
	}
	var entries []rateEntry
	for table != noTable {
		if len(entries) >= config.MaxFlowRates {
			return nil, fmt.Errorf("oversized classifier chain on %d", idx)
		}
		info, err := a.ClassifyTableInfo(ctx, &cl.ClassifyTableInfo{TableID: table})
		if err != nil {
			return nil, err
		}
		foreign := fmt.Errorf("foreign or modified policer classifier %d on %d", table, idx)
		if info.TableID != table || info.SkipNVectors != 0 || info.MatchNVectors != 3 || info.ActiveSessions != 1 || info.MissNextIndex != noTable || len(info.Mask) != 48 {
			return nil, foreign
		}
		sessions, err := a.ClassifySessionDump(ctx, &cl.ClassifySessionDump{TableID: table})
		if err != nil {
			return nil, err
		}
		s, err := sessions.Recv()
		if err != nil {
			return nil, err
		}
		if _, err = sessions.Recv(); err != io.EOF || s.TableID != table || len(s.Match) != 48 || s.OpaqueIndex != 0 || s.Advance != 0 || s.HitNextIndex == noTable {
			return nil, foreign
		}
		dump, err := a.pol.PolicerDumpV2(ctx, &policer.PolicerDumpV2{PolicerIndex: s.HitNextIndex})
		if err != nil {
			return nil, err
		}
		row, err := dump.Recv()
		if err != nil {
			return nil, err
		}
		k := rateKey{[48]byte(info.Mask), [48]byte(s.Match), row.Cir}
		if _, err = dump.Recv(); err != io.EOF || row.Name != k.name(idx, table) || policerConfig(row) != k.info() {
			return nil, foreign
		}
		entries = append(entries, rateEntry{k, table, s.HitNextIndex})
		table = info.NextTableIndex
	}
	return entries, nil
}

func (a rateAPI) bind(ctx context.Context, idx, table uint32, on bool) error {
	_, err := a.PolicerClassifySetInterface(ctx, &cl.PolicerClassifySetInterface{SwIfIndex: it.InterfaceIndex(idx), IP4TableIndex: table, IP6TableIndex: noTable, L2TableIndex: noTable, IsAdd: on})
	return err
}

func (a rateAPI) retire(ctx context.Context, entries []rateEntry) error {
	var result error
	for _, e := range entries {
		if _, err := a.ClassifyAddDelTable(ctx, &cl.ClassifyAddDelTable{TableIndex: e.table}); err != nil {
			return errors.Join(result, err)
		}
		if e.id != noTable {
			_, err := a.pol.PolicerDel(ctx, &policer.PolicerDel{PolicerIndex: e.id})
			result = errors.Join(result, err)
		}
	}
	return result
}

func (a rateAPI) stage(ctx context.Context, idx uint32, keys []rateKey) (entries []rateEntry, err error) {
	next := uint32(noTable)
	defer func() {
		slices.Reverse(entries)
		if err != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			err = errors.Join(err, a.retire(cleanup, entries))
		}
	}()
	for _, k := range slices.Backward(keys) {
		table, e := a.ClassifyAddDelTable(ctx, &cl.ClassifyAddDelTable{IsAdd: true, TableIndex: noTable, Nbuckets: 2, MemorySize: 1 << 20, MatchNVectors: 3, Mask: k.mask[:], NextTableIndex: next, MissNextIndex: noTable})
		if e != nil {
			return entries, e
		}
		next = table.NewTableIndex
		entries = append(entries, rateEntry{k, next, noTable})
		p, e := a.pol.PolicerAdd(ctx, &policer.PolicerAdd{Name: k.name(idx, next), Infos: k.info()})
		if e != nil {
			return entries, e
		}
		entries[len(entries)-1].id = p.PolicerIndex
		_, e = a.ClassifyAddDelSession(ctx, &cl.ClassifyAddDelSession{IsAdd: true, TableIndex: next, HitNextIndex: p.PolicerIndex, Match: k.match[:]})
		if e != nil {
			return entries, e
		}
	}
	return entries, nil
}

func (c *govppClient) SetFlowRates(ctx context.Context, idx uint32, rates []config.FlowRate) (func(context.Context) error, error) {
	if idx == 0 || len(rates) > config.MaxFlowRates {
		return nil, fmt.Errorf("invalid FlowSpec binding")
	}
	keys := make([]rateKey, len(rates))
	for i, r := range rates {
		k, err := rateMatch(r)
		if err != nil {
			return nil, err
		}
		keys[i] = k
	}
	a := rateAPI{cl.NewServiceClient(c.conn), policer.NewServiceClient(c.conn)}
	return a.replace(ctx, idx, keys)
}

func (a rateAPI) replace(ctx context.Context, idx uint32, keys []rateKey) (func(context.Context) error, error) {
	old, err := a.live(ctx, idx)
	if err != nil {
		return nil, err
	}
	previous := make([]rateKey, len(old))
	for i, e := range old {
		previous[i] = e.rateKey
	}
	if slices.Equal(previous, keys) {
		return nil, nil
	}
	staged, err := a.stage(ctx, idx, keys)
	if err != nil {
		return nil, err
	}
	// VPP ignores an add on an already bound interface. Stage the entire
	// chain first, detach the old head, then verify the new binding.
	clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if len(old) > 0 {
		if err = a.bind(clean, idx, old[0].table, false); err != nil {
			return nil, errors.Join(err, a.retire(clean, staged))
		}
	}
	if len(staged) > 0 {
		err = a.bind(clean, idx, staged[0].table, true)
		if err == nil {
			var got uint32
			got, err = a.binding(clean, idx)
			if err == nil && got != staged[0].table {
				err = fmt.Errorf("classifier binding mismatch on %d", idx)
			}
		}
		if err != nil {
			got, check := a.binding(clean, idx)
			if check != nil {
				return nil, errors.Join(err, check)
			}
			if got == staged[0].table {
				if e := a.bind(clean, idx, got, false); e != nil {
					return nil, errors.Join(err, e)
				}
			}
			if len(old) > 0 {
				err = errors.Join(err, a.bind(clean, idx, old[0].table, true))
			}
			return nil, errors.Join(err, a.retire(clean, staged))
		}
	}
	return func(ctx context.Context) error { _, err := a.replace(ctx, idx, previous); return err }, a.retire(clean, old)
}
