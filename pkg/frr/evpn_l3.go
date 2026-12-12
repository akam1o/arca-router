package frr

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"os/exec"
	"regexp"
)

type L3VNIState struct {
	RouterMAC [6]byte
	Peers     map[netip.Addr][6]byte
	Routes    map[netip.Prefix]map[netip.Addr]bool
}

var evpnVRFName = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,14}$`)

func ReadL3VNI(ctx context.Context, id int, local netip.Addr, vrf string, table uint32, dual bool) (L3VNIState, error) {
	return QueryL3VNI(id, local, vrf, table, func(command string) ([]byte, error) {
		return exec.CommandContext(ctx, "vtysh", "-d", "zebra", "-c", command).Output()
	}, dual)
}

func routerMAC(text string) ([6]byte, error) {
	m, err := net.ParseMAC(text)
	if err != nil || len(m) != 6 || m[0]&1 != 0 || [6]byte(m) == [6]byte{} {
		return [6]byte{}, fmt.Errorf("invalid router MAC %q", text)
	}
	return [6]byte(m), nil
}

// QueryL3VNI joins zebra's selected VRF routes with the L3 VNI's remote
// router MACs. Never import an underlay or ordinary BGP next hop.
func QueryL3VNI(id int, local netip.Addr, vrf string, table uint32, show func(string) ([]byte, error), dual bool) (L3VNIState, error) {
	var empty L3VNIState
	if !evpnVRFName.MatchString(vrf) || table == 0 || !local.Is4() {
		return empty, fmt.Errorf("invalid tenant VRF or VTEP")
	}
	read := func(cmd string, dst any) error {
		data, err := show(cmd)
		if err != nil {
			return fmt.Errorf("%s: %w", cmd, err)
		}
		if err := json.Unmarshal(data, dst); err != nil {
			return fmt.Errorf("%s: %w", cmd, err)
		}
		return nil
	}
	var info struct {
		VNI                                             int
		Type, TenantVRF, VRF, SviIntf, State, RouterMAC string
		LocalVtepIP                                     netip.Addr
	}
	if err := read(fmt.Sprintf("show evpn vni %d json", id), &info); err != nil {
		return empty, err
	}
	if info.TenantVRF == "" {
		info.TenantVRF = info.VRF // FRR 8.4
	}
	if info.VNI != id || info.Type != "L3" || info.State != "Up" || info.LocalVtepIP != local || info.TenantVRF != vrf || info.SviIntf == "" {
		return empty, fmt.Errorf("missing or mismatched L3 VNI %d for %s", id, vrf)
	}
	mac, err := routerMAC(info.RouterMAC)
	if err != nil {
		return empty, err
	}
	state := L3VNIState{RouterMAC: mac, Peers: make(map[netip.Addr][6]byte), Routes: make(map[netip.Prefix]map[netip.Addr]bool)}
	var entries map[string]json.RawMessage
	raw, err := show(fmt.Sprintf("show evpn rmac vni %d json", id))
	if err != nil {
		return empty, err
	}
	// Zebra emits no bytes for an empty RMAC table. Accept that only
	// when the independent VRF RIBs below have no installed EVPN paths;
	// otherwise the unresolved next hop rejects the entire snapshot.
	if len(bytes.TrimSpace(raw)) == 0 {
		entries = map[string]json.RawMessage{"numRmacs": json.RawMessage("0")}
	} else if err := json.Unmarshal(raw, &entries); err != nil {
		return empty, err
	}
	var count *int
	if json.Unmarshal(entries["numRmacs"], &count) != nil || count == nil || *count != len(entries)-1 {
		return empty, fmt.Errorf("incomplete router MAC table")
	}
	delete(entries, "numRmacs")
	rmacs := make(map[netip.Addr][6]byte)
	for key, data := range entries {
		var row struct {
			RouterMAC string
			VtepIP    netip.Addr
		}
		m, err := routerMAC(key)
		if err != nil || m == mac || json.Unmarshal(data, &row) != nil || row.RouterMAC != key ||
			!row.VtepIP.Is4() || !row.VtepIP.IsGlobalUnicast() || row.VtepIP == local || rmacs[row.VtepIP] != [6]byte{} {
			return empty, fmt.Errorf("invalid router MAC mapping %q", key)
		}
		rmacs[row.VtepIP] = m
	}
	for _, family := range []string{"ip", "ipv6"} {
		if family == "ipv6" && !dual {
			break
		}
		var rib map[string][]struct {
			Protocol, VRFName, Prefix string
			Table                     uint32
			Selected, Installed       bool
			Nexthops                  []struct {
				IP            netip.Addr
				Active, Fib   bool
				InterfaceName string
			}
		}
		if err := read("show "+family+" route vrf "+vrf+" json", &rib); err != nil {
			return empty, err
		}
		if len(rib) == 0 {
			return empty, fmt.Errorf("empty VRF response")
		}
		for key, paths := range rib {
			prefix, err := netip.ParsePrefix(key)
			if err != nil || prefix.Addr().Is6() != (family == "ipv6") || prefix != prefix.Masked() || len(paths) == 0 {
				return empty, fmt.Errorf("invalid VRF prefix %q", key)
			}
			for _, path := range paths {
				if path.Table != table || path.VRFName != vrf || path.Prefix != key || path.Protocol == "" {
					return empty, fmt.Errorf("mismatched VRF route %s", key)
				}
				if path.Protocol != "bgp" || !path.Selected || !path.Installed {
					continue
				}
				if len(path.Nexthops) == 0 {
					return empty, fmt.Errorf("missing next hops for installed BGP prefix %s", key)
				}
				for _, nh := range path.Nexthops {
					if !nh.Active || !nh.Fib || nh.InterfaceName != info.SviIntf {
						continue
					}
					m, ok := rmacs[nh.IP.Unmap()]
					if !ok || nh.IP.Is6() != prefix.Addr().Is6() {
						return empty, fmt.Errorf("unresolved EVPN prefix %s", key)
					}
					if state.Routes[prefix] == nil {
						state.Routes[prefix] = make(map[netip.Addr]bool)
					}
					state.Peers[nh.IP], state.Routes[prefix][nh.IP] = m, true
				}
			}
		}
	}
	return state, nil
}
