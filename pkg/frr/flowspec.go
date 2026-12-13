package frr

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/akam1o/arca-router/pkg/config"
)

type FlowSpec struct {
	Discards []config.FilterTerm
	Rates    []config.FlowRate
}

// ReadFlowSpec uses one atomic view of the selected path, peer and action.
// "detail json" instead returns unrelated arrays without path selection.
func ReadFlowSpec(ctx context.Context, peer string) (FlowSpec, error) {
	raw, err := runVtyshCommand(ctx, "show bgp ipv4 flowspec json detail")
	if err != nil {
		return FlowSpec{}, err
	}
	return decodeFlowSpec(raw, peer)
}

type flowPath struct {
	Valid             bool
	BestPath          struct{ Overall bool }
	Peer              struct{ PeerID string }
	ExtendedCommunity struct{ String string }
}

func decodeFlowSpec(raw []byte, peer string) (FlowSpec, error) {
	var table struct {
		VRFName     string
		TotalRoutes *int
		Routes      map[string]struct{ Paths []flowPath }
	}
	if err := json.Unmarshal(raw, &table); err != nil {
		return FlowSpec{}, err
	}
	if table.VRFName != "default" || table.Routes == nil || table.TotalRoutes == nil || *table.TotalRoutes != len(table.Routes) || len(table.Routes) > 1024 {
		return FlowSpec{}, fmt.Errorf("incomplete, unexpected or oversized IPv4 FlowSpec table")
	}
	var result FlowSpec
	for _, key := range slices.Sorted(maps.Keys(table.Routes)) {
		paths := table.Routes[key].Paths
		if len(paths) == 0 {
			return FlowSpec{}, fmt.Errorf("missing FlowSpec path")
		}
		for _, p := range paths {
			if !p.Valid || !p.BestPath.Overall || p.Peer.PeerID != peer {
				continue
			}
			if t, ok := flowTerm(key); ok {
				if p.ExtendedCommunity.String == "FS:rate 0.000000" {
					result.Discards = append(result.Discards, t)
				} else if kbps := flowKbps(p.ExtendedCommunity.String); kbps != 0 {
					t.Action = ""
					result.Rates = append(result.Rates, config.FlowRate{Match: t, Kbps: kbps})
				}
			}
			break
		}
	}
	if len(result.Rates) > config.MaxFlowRates {
		return FlowSpec{}, fmt.Errorf("too many IPv4 FlowSpec policers (maximum %d)", config.MaxFlowRates)
	}
	// A classifier chain stops on the first hit. Prefer more specific
	// destinations, sources, then exact protocol and port components.
	slices.SortStableFunc(result.Rates, func(a, b config.FlowRate) int {
		return cmp.Compare(flowSpecificity(b.Match), flowSpecificity(a.Match))
	})
	return result, nil
}

func flowSpecificity(t config.FilterTerm) int {
	dst, _ := netip.ParsePrefix(t.Destination)
	src, _ := netip.ParsePrefix(t.Source)
	n := dst.Bits()*256 + (src.Bits()+1)*4
	if t.Protocol != "" {
		n++
	}
	if t.DestinationPort != "" {
		n++
	}
	return n
}

// FRR renders RFC 8955 traffic-rate in bytes/s. Round down to whole
// VPP kbit/s and reject combined actions and out-of-range feed values.
func flowKbps(action string) uint32 {
	value, ok := strings.CutPrefix(action, "FS:rate ")
	if !ok {
		return 0
	}
	bps, err := strconv.ParseFloat(value, 64)
	if err != nil || !(bps >= 8000 && bps <= 12_500_000_000) {
		return 0
	}
	return uint32(bps / 125)
}

// Consume the entire FRR key, including its NLRI byte count. Never strip
// an unsupported component and thereby widen the advertised discard.
func flowTerm(key string) (config.FilterTerm, bool) {
	var t config.FilterTerm
	i := strings.LastIndexByte(key, '/')
	if i < 0 {
		return t, false
	}
	fields := strings.Fields(key[:i])
	size := 0
	prefix := func(k string, dst *string) bool {
		if len(fields) < 2 || fields[0] != k {
			return false
		}
		p, err := netip.ParsePrefix(fields[1])
		if err != nil || !p.Addr().Is4() || p != p.Masked() || p.Bits() == 0 {
			return false
		}
		*dst = p.String()
		size += 2 + (p.Bits()+7)/8
		fields = fields[2:]
		return true
	}
	if !prefix("to", &t.Destination) {
		return t, false
	}
	prefix("from", &t.Source)
	if len(fields) >= 3 && fields[0] == "proto" && fields[1] == "=" {
		t.Protocol = map[string]string{"1": "icmp", "6": "tcp", "17": "udp"}[fields[2]]
		if t.Protocol == "" {
			return t, false
		}
		fields = fields[3:]
		size += 3
	}
	if len(fields) == 3 && fields[0] == "dstp" && fields[1] == "=" {
		port, err := strconv.ParseUint(fields[2], 10, 16)
		if err != nil {
			return t, false
		}
		t.DestinationPort = fields[2]
		size += 3
		if port > 255 {
			size++
		}
		fields = fields[3:]
	}
	if len(fields) != 0 || key[i+1:] != strconv.Itoa(size) {
		return t, false
	}
	t.Name = fmt.Sprintf("fs-%x", sha256.Sum256([]byte(key)))[:27]
	t.Action = "discard"
	return t, t.Validate("inet") == nil
}
