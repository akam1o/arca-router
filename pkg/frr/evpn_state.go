package frr

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"os/exec"
	"strings"
)

// EVPNState is one L2 VNI's imported head-end replication and remote MAC state.
type EVPNState struct {
	Aliases    map[[6]byte]bool
	Peers      map[netip.Addr]bool
	MACs       map[[6]byte]netip.Addr
	Duplicates map[[6]byte]bool
}

func ReadEVPNState(ctx context.Context, vni int, local netip.Addr) (EVPNState, error) {
	return ReadSegmentState(ctx, vni, local, "")
}

func ReadSegmentState(ctx context.Context, vni int, local netip.Addr, esi string) (EVPNState, error) {
	return queryEVPNState(vni, local, esi, func(command string) ([]byte, error) {
		daemon := "zebra"
		if strings.HasPrefix(command, "show bgp ") {
			daemon = "bgpd"
		}
		return exec.CommandContext(ctx, "vtysh", "-d", daemon, "-c", command).Output()
	})
}

// QueryEVPNState accepts an alternate VTY transport for isolated FRR pathspaces.
func QueryEVPNState(vni int, local netip.Addr, show func(string) ([]byte, error)) (EVPNState, error) {
	return queryEVPNState(vni, local, "", show)
}

func queryEVPNState(vni int, local netip.Addr, esi string, show func(string) ([]byte, error)) (EVPNState, error) {
	var empty EVPNState
	data, err := show(fmt.Sprintf("show evpn vni %d json", vni))
	if err != nil {
		return empty, fmt.Errorf("read VNI: %w", err)
	}
	var info struct {
		VNI            int
		Type           string
		VtepIP         netip.Addr
		NumMacs        *int
		NumRemoteVteps json.RawMessage
		RemoteVteps    []struct {
			IP    netip.Addr
			Flood string
		}
	}
	if err := json.Unmarshal(data, &info); err != nil {
		return empty, fmt.Errorf("decode VNI: %w", err)
	}
	if info.VNI != vni || info.Type != "L2" || info.VtepIP != local || info.NumMacs == nil {
		return empty, fmt.Errorf("missing or mismatched L2 VNI %d (local VTEP %s)", vni, local)
	}
	state := EVPNState{Peers: make(map[netip.Addr]bool), MACs: make(map[[6]byte]netip.Addr)}
	// FRR 8.4 puts the addresses in the count field. Both versions can
	// omit the remote list entirely when the last IMET route is withdrawn.
	raw := info.NumRemoteVteps
	if len(raw) > 0 && raw[0] == '[' {
		var peers []netip.Addr
		if err := json.Unmarshal(raw, &peers); err != nil {
			return empty, err
		}
		for _, peer := range peers {
			state.Peers[peer] = true
		}
	} else {
		var count int
		if len(raw) > 0 && (string(raw) == "null" || json.Unmarshal(raw, &count) != nil) {
			return empty, fmt.Errorf("invalid remote VTEP count for VNI %d", vni)
		}
		if count != len(info.RemoteVteps) {
			return empty, fmt.Errorf("incomplete remote VTEP list for VNI %d", vni)
		}
		for _, peer := range info.RemoteVteps {
			if peer.Flood == "HER" {
				state.Peers[peer.IP] = true
			}
		}
	}
	for peer := range state.Peers {
		if !peer.Is4() || !peer.IsGlobalUnicast() || peer == local {
			return empty, fmt.Errorf("invalid remote VTEP %s", peer)
		}
	}
	if *info.NumMacs == 0 {
		return state, nil // FRR 8.4 returns no JSON for an empty MAC table.
	}
	command := fmt.Sprintf("show evpn mac vni %d json", vni)
	if esi != "" {
		command = fmt.Sprintf("show evpn mac vni %d detail json", vni)
	}
	data, err = show(command)
	if err != nil {
		return empty, fmt.Errorf("read MAC table: %w", err)
	}
	var table struct {
		NumMacs int
		Macs    map[string]struct {
			Type        string
			RemoteVtep  netip.Addr
			RemoteES    string
			ESI         string
			Intf        string
			PeerActive  bool
			IsDuplicate bool
		}
	}
	if err := json.Unmarshal(data, &table); err != nil {
		return empty, fmt.Errorf("decode MAC table: %w", err)
	}
	if table.NumMacs != *info.NumMacs || len(table.Macs) != table.NumMacs {
		return empty, fmt.Errorf("incomplete or changing MAC table for VNI %d", vni)
	}
	var segments map[string][]netip.Addr
	for key, entry := range table.Macs {
		alias := esi != "" && entry.ESI == esi && entry.PeerActive && entry.Intf == fmt.Sprintf("ara%d", vni)
		if entry.Type == "local" && !entry.IsDuplicate && !alias {
			continue
		}
		mac, err := net.ParseMAC(key)
		if err != nil || len(mac) != 6 || mac[0]&1 != 0 || [6]byte(mac) == [6]byte{} {
			return empty, fmt.Errorf("invalid MAC entry %q", key)
		}
		if entry.IsDuplicate {
			if state.Duplicates == nil {
				state.Duplicates = make(map[[6]byte]bool)
			}
			state.Duplicates[[6]byte(mac)] = true
			continue
		}
		if entry.Type == "local" && alias {
			if state.Aliases == nil {
				state.Aliases = make(map[[6]byte]bool)
			}
			state.Aliases[[6]byte(mac)] = true
			continue
		}
		if entry.Type == "remote" && entry.RemoteES != "" {
			if entry.RemoteVtep.IsValid() {
				return empty, fmt.Errorf("ambiguous EVPN next hop for %s", key)
			}
			if segments == nil {
				segments, err = remoteSegments(vni, state.Peers, show)
				if err != nil {
					return empty, err
				}
			}
			if peer := segmentPeer([6]byte(mac), segments[entry.RemoteES]); peer.IsValid() {
				state.MACs[[6]byte(mac)] = peer
			}
			continue
		}
		if entry.Type != "remote" || !entry.RemoteVtep.Is4() {
			return empty, fmt.Errorf("invalid remote MAC entry %q", key)
		}
		if state.Peers[entry.RemoteVtep] {
			state.MACs[[6]byte(mac)] = entry.RemoteVtep
		}
	}
	return state, nil
}
