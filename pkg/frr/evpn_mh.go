package frr

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
)

// A Type 2 MAC can outlive a failed PE's attachment. Require both Type 1
// advertisements for this exact VNI as well as an imported IMET tunnel.
func remoteSegments(vni int, peers map[netip.Addr]bool, show func(string) ([]byte, error)) (map[string][]netip.Addr, error) {
	data, err := show(fmt.Sprintf("show bgp l2vpn evpn es-evi vni %d json detail", vni))
	if err != nil {
		return nil, fmt.Errorf("read EVPN ES-EVI: %w", err)
	}
	var entries []struct {
		ESI   string
		VNI   int
		Type  []string
		Vteps []struct {
			IP    netip.Addr `json:"vtep_ip"`
			Flags []string
		}
	}
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, fmt.Errorf("decode EVPN ES-EVI: %w", err)
	}
	if entries == nil {
		return nil, fmt.Errorf("missing EVPN ES-EVI snapshot")
	}
	result := make(map[string][]netip.Addr)
	for _, entry := range entries {
		if entry.VNI != vni || entry.ESI == "" {
			return nil, fmt.Errorf("mismatched ES-EVI for VNI %d", vni)
		}
		if slices.Contains(entry.Type, "local") || !slices.Contains(entry.Type, "remote") {
			continue
		}
		for _, vtep := range entry.Vteps {
			if peers[vtep.IP] && slices.Contains(vtep.Flags, "ead-per-es") && slices.Contains(vtep.Flags, "ead-per-evi") {
				result[entry.ESI] = append(result[entry.ESI], vtep.IP)
			}
		}
	}
	return result, nil
}

// VPP's L2 FIB has one output per MAC. Rendezvous hashing spreads MACs
// across active PEs and moves only the failed PE's share on withdrawal.
func segmentPeer(mac [6]byte, peers []netip.Addr) netip.Addr {
	var best netip.Addr
	var score uint64
	for _, peer := range peers {
		ip := peer.As4()
		digest := sha256.Sum256(append(mac[:], ip[:]...))
		n := binary.BigEndian.Uint64(digest[:8])
		if !best.IsValid() || n > score || (n == score && peer.Less(best)) {
			best, score = peer, n
		}
	}
	return best
}
