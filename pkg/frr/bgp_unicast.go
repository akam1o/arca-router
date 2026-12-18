package frr

import (
	"context"
	"encoding/json"
	"net/netip"
)

// UnicastPeer keeps missing prefix counts distinct from a real withdrawal.
type UnicastPeer struct {
	State    string  `json:"state"`
	Received *uint32 `json:"pfxRcd"`
}

type UnicastFamily struct {
	Peers map[netip.Addr]UnicastPeer `json:"peers"`
}

// ReadUnicastSummary preserves the AFI/SAFI boundaries that the neighbor
// inventory deliberately merges. Ignore VPN, EVPN and FlowSpec summaries.
func ReadUnicastSummary(ctx context.Context) ([2]UnicastFamily, error) {
	data, err := runVtyshCommand(ctx, "show bgp summary json")
	if err != nil {
		return [2]UnicastFamily{}, err
	}
	return parseUnicastSummary(data)
}

func parseUnicastSummary(data []byte) ([2]UnicastFamily, error) {
	var summary struct {
		IPv4 UnicastFamily `json:"ipv4Unicast"`
		IPv6 UnicastFamily `json:"ipv6Unicast"`
	}
	err := json.Unmarshal(data, &summary)
	return [2]UnicastFamily{summary.IPv4, summary.IPv6}, err
}
