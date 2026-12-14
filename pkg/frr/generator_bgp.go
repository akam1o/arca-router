package frr

import (
	"fmt"
	"net"
	"sort"
	"strings"

	"github.com/akam1o/arca-router/pkg/config"
)

// GenerateBGPConfig generates FRR BGP configuration from BGPConfig.
// It returns the configuration as a string and any error encountered.
func GenerateBGPConfig(cfg *BGPConfig) (string, error) {
	if cfg == nil {
		return "", nil
	}
	if err := validateBGPConfig(cfg); err != nil {
		return "", err
	}

	var b strings.Builder

	if cfg.RPKICache != "" {
		addr, err := config.ParseRPKICache(cfg.RPKICache)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "rpki\n rpki cache tcp %s %d preference 1\nexit\n!\n", addr.Addr(), addr.Port())
	}
	// Router BGP section
	b.WriteString("!\n")
	fmt.Fprintf(&b, "router bgp %d\n", cfg.ASN)

	// BGP router-id
	if cfg.RouterID != "" {
		fmt.Fprintf(&b, " bgp router-id %s\n", cfg.RouterID)
	}
	// Junos accepts all BGP routes without an import policy. FRR otherwise
	// discards eBGP updates (RFC 8212) until a policy is attached.
	b.WriteString(" no bgp ebgp-requires-policy\n")

	// Sort neighbors for deterministic output (test stability)
	neighbors := make([]BGPNeighbor, len(cfg.Neighbors))
	copy(neighbors, cfg.Neighbors)
	sort.Slice(neighbors, func(i, j int) bool {
		return neighbors[i].IP < neighbors[j].IP
	})

	// BGP neighbors
	for _, n := range neighbors {
		fmt.Fprintf(&b, " neighbor %s remote-as %d\n", n.IP, n.RemoteAS)

		if n.Description != "" {
			fmt.Fprintf(&b, " neighbor %s description %s\n", n.IP, escapeDescription(n.Description))
		}

		if n.UpdateSource != "" {
			fmt.Fprintf(&b, " neighbor %s update-source %s\n", n.IP, n.UpdateSource)
		}

		if n.BFDProfile != "" {
			fmt.Fprintf(&b, " neighbor %s bfd profile %s\n", n.IP, n.BFDProfile)
		} else if n.BFD {
			fmt.Fprintf(&b, " neighbor %s bfd\n", n.IP)
		}
	}

	// Address families
	if cfg.IPv4Unicast {
		b.WriteString(" !\n")
		b.WriteString(" address-family ipv4 unicast\n")

		for _, n := range neighbors {
			if n.VPNv4 || n.VPNv6 {
				fmt.Fprintf(&b, "  no neighbor %s activate\n", n.IP)
			} else if !n.IsIPv6 {
				fmt.Fprintf(&b, "  neighbor %s activate\n", n.IP)
				if n.SoftReconfigurationInbound {
					fmt.Fprintf(&b, "  neighbor %s soft-reconfiguration inbound\n", n.IP)
				}

				// Apply route-maps (import/export policies)
				if n.RouteMapIn != "" {
					fmt.Fprintf(&b, "  neighbor %s route-map %s in\n", n.IP, n.RouteMapIn)
				}
				if n.RouteMapOut != "" {
					fmt.Fprintf(&b, "  neighbor %s route-map %s out\n", n.IP, n.RouteMapOut)
				}
			}
		}
		writeBGPRedistributions(&b, cfg.Redistributions, false)

		b.WriteString(" exit-address-family\n")
	}

	if cfg.IPv6Unicast {
		b.WriteString(" !\n")
		b.WriteString(" address-family ipv6 unicast\n")

		for _, n := range neighbors {
			if n.IsIPv6 {
				fmt.Fprintf(&b, "  neighbor %s activate\n", n.IP)
				if n.SoftReconfigurationInbound {
					fmt.Fprintf(&b, "  neighbor %s soft-reconfiguration inbound\n", n.IP)
				}

				// Apply route-maps (import/export policies)
				if n.RouteMapIn != "" {
					fmt.Fprintf(&b, "  neighbor %s route-map %s in\n", n.IP, n.RouteMapIn)
				}
				if n.RouteMapOut != "" {
					fmt.Fprintf(&b, "  neighbor %s route-map %s out\n", n.IP, n.RouteMapOut)
				}
			}
		}
		writeBGPRedistributions(&b, cfg.Redistributions, true)

		b.WriteString(" exit-address-family\n")
	}

	for _, family := range []string{"ipv4", "ipv6"} {
		started := false
		for _, n := range neighbors {
			if (family == "ipv4" && !n.VPNv4) || (family == "ipv6" && !n.VPNv6) {
				continue
			}
			if !started {
				fmt.Fprintf(&b, " !\n address-family %s vpn\n", family)
				started = true
			}
			fmt.Fprintf(&b, "  neighbor %s activate\n  neighbor %s send-community extended\n", n.IP, n.IP)
		}
		if started {
			b.WriteString(" exit-address-family\n")
		}
	}
	if cfg.FlowPeer != "" {
		// Scope FRR's own PBR to a reserved, absent device. Enforcement
		// belongs to the selected VPP input ACL, not every Linux port.
		b.WriteString(" !\n address-family ipv4 flowspec\n  local-install arca-fs-null\n")
		fmt.Fprintf(&b, "  neighbor %s activate\n", cfg.FlowPeer)
		b.WriteString(" exit-address-family\n")
	}
	if cfg.EVPN != nil {
		evpnConfig, err := GenerateEVPNConfig(cfg.EVPN, neighbors)
		if err != nil {
			return "", err
		}
		b.WriteString(evpnConfig)
	}

	b.WriteString("!\n")

	return b.String(), nil
}

func writeBGPRedistributions(b *strings.Builder, redistributions []BGPRedistribution, ipv6 bool) {
	for _, r := range redistributions {
		if r.IPv6 != ipv6 {
			continue
		}
		if r.RouteMap != "" {
			fmt.Fprintf(b, "  redistribute %s route-map %s\n", r.Protocol, r.RouteMap)
		} else {
			fmt.Fprintf(b, "  redistribute %s\n", r.Protocol)
		}
	}
}

// bgpExportRedistributions derives `redistribute` statements from the
// `from protocol` conditions of BGP export policies. Junos export policies see
// every active route, while FRR outbound route-maps only see the BGP table, so
// matched non-BGP protocols must be redistributed first. When neighbors use
// different export policies for one protocol, the routes are redistributed
// unfiltered and each neighbor's outbound route-map still applies.
func bgpExportRedistributions(cfg *BGPConfig, routeMaps []RouteMap) []BGPRedistribution {
	if cfg == nil {
		return nil
	}
	maps := make(map[string]RouteMap, len(routeMaps))
	for _, rm := range routeMaps {
		maps[rm.Name] = rm
	}
	type key struct {
		protocol string
		ipv6     bool
	}
	selected := make(map[key]string)
	var order []key
	for _, n := range cfg.Neighbors {
		rm, ok := maps[n.RouteMapOut]
		if n.RouteMapOut == "" || !ok {
			continue
		}
		for _, entry := range rm.Entries {
			protocol := entry.MatchProtocol
			if n.IsIPv6 && protocol == "ospf" || !n.IsIPv6 && protocol == "ospf6" {
				continue
			}
			switch protocol {
			case "static", "connected", "ospf", "ospf6":
			default:
				continue
			}
			k := key{protocol: protocol, ipv6: n.IsIPv6}
			current, seen := selected[k]
			if !seen {
				selected[k] = n.RouteMapOut
				order = append(order, k)
			} else if current != n.RouteMapOut {
				selected[k] = ""
			}
		}
	}
	sort.SliceStable(order, func(i, j int) bool {
		if order[i].ipv6 != order[j].ipv6 {
			return !order[i].ipv6
		}
		return order[i].protocol < order[j].protocol
	})
	redistributions := make([]BGPRedistribution, 0, len(order))
	for _, k := range order {
		redistributions = append(redistributions, BGPRedistribution{Protocol: k.protocol, RouteMap: selected[k], IPv6: k.ipv6})
	}
	return redistributions
}

func validateBGPConfig(cfg *BGPConfig) error {
	if cfg.ASN == 0 {
		return NewInvalidConfigError("BGP ASN is required")
	}
	if cfg.RouterID != "" {
		routerID := net.ParseIP(cfg.RouterID)
		if routerID == nil || routerID.To4() == nil {
			return NewInvalidConfigError(fmt.Sprintf("invalid BGP router-id: %s", cfg.RouterID))
		}
	}
	neighbors := make(map[string]struct{}, len(cfg.Neighbors))
	for _, neighbor := range cfg.Neighbors {
		if err := validateBGPNeighbor(&neighbor); err != nil {
			return err
		}
		peerIP := net.ParseIP(neighbor.IP)
		peerKey := peerIP.String()
		if _, ok := neighbors[peerKey]; ok {
			return NewInvalidConfigError(fmt.Sprintf("BGP neighbor %s is duplicated", neighbor.IP))
		}
		neighbors[peerKey] = struct{}{}
		isIPv6 := peerIP.To4() == nil
		if isIPv6 != neighbor.IsIPv6 {
			return NewInvalidConfigError(fmt.Sprintf("BGP neighbor %s address family does not match configured address family", neighbor.IP))
		}
	}
	if cfg.FlowPeer != "" {
		if _, ok := neighbors[cfg.FlowPeer]; !ok || net.ParseIP(cfg.FlowPeer).To4() == nil {
			return NewInvalidConfigError("invalid FlowSpec IPv4 neighbor")
		}
	}
	return nil
}

// validateBGPNeighbor validates a BGP neighbor configuration.
func validateBGPNeighbor(n *BGPNeighbor) error {
	if n.IP == "" {
		return NewInvalidConfigError("BGP neighbor IP is required")
	}

	// Validate IP address format
	if net.ParseIP(n.IP) == nil {
		return NewInvalidConfigError(fmt.Sprintf("invalid BGP neighbor IP: %s", n.IP))
	}

	if n.RemoteAS == 0 {
		return NewInvalidConfigError(fmt.Sprintf("BGP neighbor %s: remote-as is required", n.IP))
	}

	// Validate AS number range (1-4294967295)
	// RemoteAS is uint32; upper bound is implied by the type.
	if n.RemoteAS < 1 {
		return NewInvalidConfigError(fmt.Sprintf("BGP neighbor %s: invalid AS number %d (must be 1-4294967295)", n.IP, n.RemoteAS))
	}

	return nil
}

// escapeDescription escapes special characters in description strings.
// FRR descriptions should be quoted if they contain spaces.
func escapeDescription(desc string) string {
	if strings.Contains(desc, " ") || strings.Contains(desc, "\t") {
		// Quote the description if it contains whitespace
		return fmt.Sprintf("\"%s\"", strings.ReplaceAll(desc, "\"", "\\\""))
	}
	return desc
}

// isIPv6 checks if an IP address is IPv6.
func isIPv6(ipStr string) bool {
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return false
	}
	return ip.To4() == nil
}
