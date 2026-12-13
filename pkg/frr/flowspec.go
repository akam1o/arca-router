package frr

import (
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

// ReadFlowSpec uses one atomic view of the selected path, peer and action.
// "detail json" instead returns unrelated arrays without path selection.
func ReadFlowSpec(ctx context.Context, peer string) ([]config.FilterTerm, error) {
	raw, err := runVtyshCommand(ctx, "show bgp ipv4 flowspec json detail")
	if err != nil {
		return nil, err
	}
	return decodeFlowSpec(raw, peer)
}

type flowPath struct {
	Valid             bool
	BestPath          struct{ Overall bool }
	Peer              struct{ PeerID string }
	ExtendedCommunity struct{ String string }
}

func decodeFlowSpec(raw []byte, peer string) ([]config.FilterTerm, error) {
	var table struct {
		VRFName     string
		TotalRoutes *int
		Routes      map[string]struct{ Paths []flowPath }
	}
	if err := json.Unmarshal(raw, &table); err != nil {
		return nil, err
	}
	if table.VRFName != "default" || table.Routes == nil || table.TotalRoutes == nil || *table.TotalRoutes != len(table.Routes) || len(table.Routes) > 1024 {
		return nil, fmt.Errorf("incomplete, unexpected or oversized IPv4 FlowSpec table")
	}
	var terms []config.FilterTerm
	for _, key := range slices.Sorted(maps.Keys(table.Routes)) {
		paths := table.Routes[key].Paths
		if len(paths) == 0 {
			return nil, fmt.Errorf("missing FlowSpec path")
		}
		for _, p := range paths {
			if !p.Valid || !p.BestPath.Overall || p.Peer.PeerID != peer || p.ExtendedCommunity.String != "FS:rate 0.000000" {
				continue
			}
			if t, ok := flowTerm(key); ok {
				terms = append(terms, t)
			}
			break
		}
	}
	return terms, nil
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
