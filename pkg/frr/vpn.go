package frr

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
)

type VPNTable struct {
	RD             string
	ID             uint32
	Export, Import bool
}

type VPNLabel struct {
	Table uint32
	IPv6  bool
}

type VPNPath struct {
	Table              uint32
	Interface          string
	Prefix             netip.Prefix
	NextHop            netip.Addr
	Transport, Service uint32
}

type VPNState struct {
	Labels map[uint32]VPNLabel
	Paths  []VPNPath
}

var vpnName = regexp.MustCompile(`^[a-zA-Z0-9_.-]+$`)

func ReadVPNState(ctx context.Context, tables map[string]VPNTable, v4, v6 bool) (VPNState, error) {
	s := VPNState{Labels: make(map[uint32]VPNLabel)}
	if len(tables) == 0 {
		return s, nil
	}
	raw, err := runVtyshCommand(ctx, "show mpls table json")
	if err != nil {
		return s, err
	}
	installed, err := installedVPNLabels(raw)
	if err != nil {
		return s, err
	}
	for _, family := range []string{"ipv4", "ipv6"} {
		if (family == "ipv4" && !v4) || (family == "ipv6" && !v6) {
			continue
		}
		raw, err := runVtyshCommand(ctx, "show bgp "+family+" vpn json detail")
		if err != nil {
			return s, err
		}
		if err := s.addLocalLabels(raw, tables, installed, family == "ipv6"); err != nil {
			return s, err
		}
	}
	for name, table := range tables {
		if !v6 || !table.Import {
			continue
		}
		if !vpnName.MatchString(name) {
			return s, fmt.Errorf("invalid VPN table name %q", name)
		}
		raw, err := runVtyshCommand(ctx, "show ipv6 route vrf "+name+" bgp json")
		if err != nil {
			return s, err
		}
		paths, err := vpnPaths(raw, name, table.ID)
		if err != nil {
			return s, err
		}
		s.Paths = append(s.Paths, paths...)
	}
	return s, nil
}

func (s VPNState) addLocalLabels(raw []byte, tables map[string]VPNTable, installed map[uint32]string, ipv6 bool) error {
	// With no NLRI, vtysh returns an empty object on a successful show.
	// A missing bgpd is a command error handled by runVtyshCommand.
	if bytes.Equal(bytes.TrimSpace(raw), []byte("{}")) {
		return nil
	}
	var bgp struct {
		VRFName string
		Routes  struct {
			RouteDistinguishers map[string]map[string]struct {
				Paths []struct {
					NHVRFName             string
					Valid, Sourced, Local bool
					BestPath              struct{ Overall bool }
					RemoteLabel           uint32
				}
			}
		}
	}
	if err := json.Unmarshal(raw, &bgp); err != nil {
		return fmt.Errorf("invalid BGP VPN detail JSON: %w", err)
	}
	if bgp.VRFName != "default" {
		return fmt.Errorf("BGP VPN detail: expected default VRF, got %q", bgp.VRFName)
	}
	for rd, networks := range bgp.Routes.RouteDistinguishers {
		for _, network := range networks {
			for _, path := range network.Paths {
				t := tables[path.NHVRFName]
				// FRR calls the advertised service label remoteLabel even
				// for routes locally sourced from a tenant VRF.
				label := path.RemoteLabel
				if !t.Export || t.RD != rd || !path.Valid || !path.Sourced || !path.Local || !path.BestPath.Overall || installed[label] != path.NHVRFName {
					continue
				}
				next := VPNLabel{Table: t.ID, IPv6: ipv6}
				if old, ok := s.Labels[label]; ok && old != next {
					return fmt.Errorf("ambiguous VPN label %d", label)
				}
				s.Labels[label] = next
			}
		}
	}
	return nil
}

// Zebra's MPLS table associates a label with a VRF, but not an address
// family. Cross-check it against locally originated VPN routes in bgpd.
func installedVPNLabels(raw []byte) (map[uint32]string, error) {
	var entries map[string]struct {
		InLabel   uint32
		Installed bool
		Nexthops  []struct {
			Type, Interface string
			Installed       bool
			OutLabel        uint32
		}
	}
	if err := json.Unmarshal(raw, &entries); err != nil || entries == nil {
		return nil, fmt.Errorf("invalid MPLS table JSON: %v", err)
	}
	labels := make(map[uint32]string)
	for key, e := range entries {
		if !e.Installed || len(e.Nexthops) != 1 || e.InLabel < 16 || e.InLabel >= 1<<20 || key != strconv.Itoa(int(e.InLabel)) {
			continue
		}
		n := e.Nexthops[0]
		if n.Installed && n.Type == "BGP" && n.OutLabel == 3 {
			labels[e.InLabel] = n.Interface
		}
	}
	return labels, nil
}

// Linux may reject an IPv6 route with an IPv4 MPLS next hop. Read the
// selected RIB path, including its resolved transport and service labels.
func vpnPaths(raw []byte, vrf string, table uint32) ([]VPNPath, error) {
	var routes map[string][]struct {
		Selected                  bool
		Protocol, VRFName, Prefix string
		Table                     uint32
		Nexthops                  []struct {
			Active, Resolver       bool
			IP, InterfaceName, VRF string
			Labels                 []uint32
		}
	}
	if err := json.Unmarshal(raw, &routes); err != nil || routes == nil {
		return nil, fmt.Errorf("invalid VPNv6 RIB JSON: %v", err)
	}
	var paths []VPNPath
	for key, entries := range routes {
		prefix, err := netip.ParsePrefix(key)
		if err != nil || !prefix.Addr().Is6() || prefix.Addr().Is4In6() || prefix.Masked() != prefix {
			continue
		}
		for _, r := range entries {
			if !r.Selected || r.Protocol != "bgp" || r.VRFName != vrf || r.Table != table || r.Prefix != key {
				continue
			}
			for _, n := range r.Nexthops {
				if !n.Active || !n.Resolver || n.VRF != "default" || n.InterfaceName == "" || len(n.Labels) != 2 {
					continue
				}
				hop, err := netip.ParseAddr(n.IP)
				if err != nil || !hop.Is4() || !hop.IsGlobalUnicast() ||
					n.Labels[0] < 16 || n.Labels[0] >= 1<<20 || n.Labels[1] < 16 || n.Labels[1] >= 1<<20 {
					continue
				}
				paths = append(paths, VPNPath{table, n.InterfaceName, prefix, hop, n.Labels[0], n.Labels[1]})
			}
		}
	}
	return paths, nil
}
