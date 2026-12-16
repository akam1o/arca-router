package frr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"os/exec"
	"regexp"
	"strings"
)

var trackInterface = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,14}$`)

// SetVRRPShutdown changes only live FRR state. Never persist a path failure.
func SetVRRPShutdown(ctx context.Context, iface string, id int, down bool) error {
	if !trackInterface.MatchString(iface) || id < 1 || id > 255 {
		return fmt.Errorf("invalid VRRP target")
	}
	cmd := fmt.Sprintf("vrrp %d shutdown", id)
	if !down {
		cmd = "no " + cmd
	}
	_, err := runVtyshSession(ctx, []string{"configure terminal", "interface " + iface, cmd, "end"})
	return err
}

// BFDPathUp reads one snapshot without the per-session counter queries.
func BFDPathUp(ctx context.Context, peer netip.Addr) (bool, error) {
	data, err := runVtyshCommand(ctx, "show bfd peers json")
	if err != nil {
		return false, err
	}
	return bfdPathState(data, peer)
}

func bfdPathState(data []byte, peer netip.Addr) (bool, error) {
	status, err := ParseBFDStatusJSON(data)
	if err != nil {
		return false, err
	}
	var states []string
	for _, p := range status.Peers {
		if addr, err := netip.ParseAddr(p.Peer); err == nil && addr == peer && (p.VRF == "" || p.VRF == "default") {
			states = append(states, strings.ToLower(p.Status))
		}
	}
	if len(states) != 1 || (states[0] != "up" && states[0] != "down") {
		return false, fmt.Errorf("expected one unambiguous up/down BFD session for %s", peer)
	}
	return states[0] == "up", nil
}

// MainRouteUp requires an exact unicast route, not a covering fallback.
func MainRouteUp(ctx context.Context, prefix netip.Prefix) (bool, error) {
	ip, err := lookupIPPath()
	if err != nil {
		return false, err
	}
	family := "-4"
	if prefix.Addr().Is6() {
		family = "-6"
	}
	data, err := exec.CommandContext(ctx, ip, "-j", family, "route", "show", "table", "main", "exact", prefix.String()).Output()
	if err != nil {
		return false, err
	}
	return usableRoute(data)
}

func usableRoute(data []byte) (bool, error) {
	var rows []struct {
		Dst   string   `json:"dst"`
		Type  string   `json:"type"`
		Flags []string `json:"flags"`
	}
	if err := json.Unmarshal(data, &rows); err != nil || rows == nil {
		return false, fmt.Errorf("invalid route snapshot")
	}
	for _, row := range rows {
		if row.Dst == "" {
			return false, fmt.Errorf("missing route destination")
		}
		if row.Type != "" && row.Type != "unicast" {
			continue
		}
		up := true
		for _, flag := range row.Flags {
			if flag == "linkdown" || flag == "dead" {
				up = false
			}
		}
		if up {
			return true, nil
		}
	}
	return false, nil
}
