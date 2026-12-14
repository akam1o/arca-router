package frr

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/netip"
	"os/exec"
	"slices"
)

// LocalSegment is zebra's election result for one managed access bond.
type LocalSegment struct {
	Up    bool
	DF    bool
	Peers []netip.Addr
}

func ReadLocalSegment(ctx context.Context, vni int, esi string, preference int) (LocalSegment, error) {
	data, err := exec.CommandContext(ctx, "vtysh", "-d", "zebra", "-c", "show evpn es detail json").Output()
	if err != nil {
		return LocalSegment{}, fmt.Errorf("read EVPN segments: %w", err)
	}
	return localSegment(data, vni, esi, preference)
}

func localSegment(data []byte, vni int, esi string, preference int) (LocalSegment, error) {
	var entries []struct {
		ESI, AccessPort        string
		VNICount, DFPreference int
		Flags                  []string
		Vteps                  []struct{ Vtep netip.Addr }
	}
	if err := json.Unmarshal(data, &entries); err != nil {
		return LocalSegment{}, fmt.Errorf("decode EVPN segments: %w", err)
	}
	var result LocalSegment
	found := false
	for _, e := range entries {
		if e.ESI != esi {
			continue
		}
		has := func(flag string) bool { return slices.Contains(e.Flags, flag) }
		if found || e.AccessPort != fmt.Sprintf("ara%d", vni) || e.VNICount != 1 || e.DFPreference != preference ||
			!has("local") || !has("bridgePort") || !has("readyForBgp") || has("bypass") || has("df") == has("nonDF") {
			return LocalSegment{}, fmt.Errorf("inconsistent local segment %s on VNI %d", esi, vni)
		}
		found = true
		result.Up = has("operUp")
		result.DF = result.Up && has("df")
		for _, peer := range e.Vteps {
			if !peer.Vtep.Is4() || !peer.Vtep.IsGlobalUnicast() {
				return LocalSegment{}, fmt.Errorf("invalid peer on segment %s", esi)
			}
			result.Peers = append(result.Peers, peer.Vtep)
		}
	}
	if !found {
		return LocalSegment{}, fmt.Errorf("missing local segment %s on VNI %d", esi, vni)
	}
	return result, nil
}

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
