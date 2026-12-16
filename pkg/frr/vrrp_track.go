package frr

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os/exec"
	"regexp"
	"strings"
	"time"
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
	data, err := readBFDPeers(ctx)
	if err != nil {
		return false, err
	}
	return bfdPathState(data, peer)
}

// Avoid launching vtysh and connecting to every FRR daemon on each tick.
// Only this fixed read uses the local FRR VTY protocol. Keep vtysh for
// installations with nonstandard socket locations or permissions.
func readBFDPeers(ctx context.Context) ([]byte, error) {
	const command = "show bfd peers json"
	ctx, cancel := context.WithTimeout(ctx, 400*time.Millisecond)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", "/run/frr/bfdd.vty")
	if err != nil {
		return runVtyshCommand(ctx, command)
	}
	defer func() { _ = conn.Close() }()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, err
	}
	if _, err := io.WriteString(conn, command+"\x00"); err != nil {
		return nil, err
	}
	return readBFDReply(conn)
}

func readBFDReply(r io.Reader) ([]byte, error) {
	// FRR terminates the JSON with three NULs followed by the command status.
	reader := bufio.NewReader(io.LimitReader(r, 4<<20))
	data, err := reader.ReadBytes(0)
	if err != nil {
		return nil, err
	}
	var tail [3]byte
	if _, err := io.ReadFull(reader, tail[:]); err != nil || tail != [3]byte{} {
		return nil, fmt.Errorf("incomplete or failed bfdd reply")
	}
	return data[:len(data)-1], nil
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
