package frr

import (
	"fmt"
	"net/netip"
	"sort"
	"strconv"
	"strings"

	"github.com/akam1o/arca-router/pkg/config"
)

// GenerateVRFConfig generates FRR VRF and VPN route-leaking configuration.
func GenerateVRFConfig(vrfs []VRFConfig) (string, error) {
	if len(vrfs) == 0 {
		return "", nil
	}

	sorted := append([]VRFConfig(nil), vrfs...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })

	var b strings.Builder
	for _, vrf := range sorted {
		if vrf.Name == "" {
			return "", NewInvalidConfigError("VRF name is required")
		}
		if vrf.VNI < 0 || vrf.VNI > 16777215 {
			return "", NewInvalidConfigError(fmt.Sprintf("VRF %s: VNI must be between 1 and 16777215", vrf.Name))
		}
		// FRR learns VRFs from the Linux VRF device arca-routerd creates; a
		// "vrf" stanza is only needed for VRF-level settings. FRR 8.x
		// frr-reload.py mishandles an empty one ("vrf-policy" errors).
		if vrf.VNI > 0 {
			fmt.Fprintf(&b, "vrf %s\n", vrf.Name)
			fmt.Fprintf(&b, " vni %d\n", vrf.VNI)
			b.WriteString(" exit-vrf\n")
			b.WriteString("!\n")
		}

		if !vrfHasBGPConfig(vrf) {
			continue
		}
		if vrf.ASN == 0 {
			return "", NewInvalidConfigError(fmt.Sprintf("VRF %s: BGP ASN is required for VPN/EVPN import/export", vrf.Name))
		}

		if vrfHasVPNConfig(vrf) {
			for _, family := range []string{"ipv4", "ipv6"} {
				fmt.Fprintf(&b, "router bgp %d vrf %s\n", vrf.ASN, vrf.Name)
				if vrf.VPNRouterID != "" {
					fmt.Fprintf(&b, " bgp router-id %s\n", vrf.VPNRouterID)
				}
				b.WriteString(" !\n")
				fmt.Fprintf(&b, " address-family %s unicast\n", family)
				// Bind filters before enabling route exchange. A live vtysh
				// session processes each command as soon as it is received.
				if vrf.ImportRouteMap != "" {
					fmt.Fprintf(&b, "  route-map vpn import %s\n", vrf.ImportRouteMap)
				}
				if vrf.ExportRouteMap != "" {
					fmt.Fprintf(&b, "  route-map vpn export %s\n", vrf.ExportRouteMap)
				}
				if len(vrf.ExportTargets) > 0 {
					for _, prefix := range vrf.VPNNetworks {
						if prefix.Addr().Is4() == (family == "ipv4") {
							fmt.Fprintf(&b, "  network %s\n", prefix)
						}
					}
					if vrf.RouteDistinguisher == "" {
						return "", NewInvalidConfigError(fmt.Sprintf("VRF %s: route-distinguisher is required for VPN export", vrf.Name))
					}
					fmt.Fprintf(&b, "  rd vpn export %s\n", vrf.RouteDistinguisher)
					if family == "ipv6" && vrf.VPNv6NextHop.Is4() {
						// RFC 4659: a VPNv6 route over an IPv4 LSP carries
						// the PE transport address as an IPv4-mapped next hop.
						fmt.Fprintf(&b, "  nexthop vpn export ::ffff:%s\n", vrf.VPNv6NextHop)
					}
					b.WriteString("  label vpn export auto\n")
					fmt.Fprintf(&b, "  rt vpn export %s\n", strings.Join(vrf.ExportTargets, " "))
					b.WriteString("  export vpn\n")
				}
				if len(vrf.ImportTargets) > 0 {
					fmt.Fprintf(&b, "  rt vpn import %s\n", strings.Join(vrf.ImportTargets, " "))
					b.WriteString("  import vpn\n")
				}
				b.WriteString(" exit-address-family\n")
				b.WriteString("!\n")
			}
		}

		if vrf.EVPN != nil {
			if err := writeVRFEVPNConfig(&b, vrf); err != nil {
				return "", err
			}
		}
	}
	return b.String(), nil
}

func convertVRFConfig(cfg *config.Config, routeMaps []RouteMap) ([]VRFConfig, error) {
	vrfs, _, err := convertVRFConfigWithPolicyChains(cfg, routeMaps)
	return vrfs, err
}

func convertVRFConfigWithPolicyChains(cfg *config.Config, routeMaps []RouteMap) ([]VRFConfig, []RouteMap, error) {
	if cfg == nil || len(cfg.RoutingInstances) == 0 {
		return nil, nil, nil
	}

	var asn uint32
	if cfg.RoutingOptions != nil {
		asn = cfg.RoutingOptions.AutonomousSystem
	}
	routeMapByName := make(map[string]RouteMap, len(routeMaps))
	for _, routeMap := range routeMaps {
		routeMapByName[routeMap.Name] = routeMap
	}

	names := make([]string, 0, len(cfg.RoutingInstances))
	for name := range cfg.RoutingInstances {
		names = append(names, name)
	}
	sort.Strings(names)

	vrfs := make([]VRFConfig, 0, len(names))
	var extraRouteMaps []RouteMap
	var vpnSource netip.Addr
	var routerID string
	if cfg.Protocols != nil && cfg.Protocols.BGP != nil {
		for _, group := range cfg.Protocols.BGP.Groups {
			if group != nil && (group.VPNv4 || group.VPNv6) && cfg.RoutingOptions != nil {
				routerID = cfg.RoutingOptions.RouterID
			}
			if group != nil && group.VPNv6 {
				for _, peer := range group.Neighbors {
					if peer != nil {
						vpnSource, _ = netip.ParseAddr(peer.LocalAddress)
					}
				}
			}
		}
	}
	for _, name := range names {
		instance := cfg.RoutingInstances[name]
		if instance == nil {
			continue
		}

		importTargets, exportTargets := routingInstanceTargets(instance)
		importRouteMap, importExtra, err := composeVRFPolicyRouteMap(name, "IMPORT", instance.VRFImport, routeMapByName)
		if err != nil {
			return nil, nil, err
		}
		exportRouteMap, exportExtra, err := composeVRFPolicyRouteMap(name, "EXPORT", instance.VRFExport, routeMapByName)
		if err != nil {
			return nil, nil, err
		}
		if importRouteMap != "" && len(importTargets) == 0 {
			return nil, nil, fmt.Errorf("routing-instance %s: vrf-import requires an import vrf-target", name)
		}
		if exportRouteMap != "" && len(exportTargets) == 0 {
			return nil, nil, fmt.Errorf("routing-instance %s: vrf-export requires an export vrf-target", name)
		}
		if len(exportTargets) > 0 && instance.RouteDistinguisher == "" {
			return nil, nil, fmt.Errorf("routing-instance %s: route-distinguisher is required for VPN export", name)
		}
		if vrfNeedsBGP(importTargets, exportTargets, importRouteMap, exportRouteMap) && asn == 0 {
			return nil, nil, fmt.Errorf("routing-instance %s: routing-options autonomous-system is required for VPN import/export", name)
		}

		extraRouteMaps = append(extraRouteMaps, importExtra...)
		extraRouteMaps = append(extraRouteMaps, exportExtra...)
		vrfs = append(vrfs, VRFConfig{
			VPNRouterID:        routerID,
			VPNv6NextHop:       vpnSource,
			VPNNetworks:        vpnNetworks(cfg, instance),
			Name:               name,
			ASN:                asn,
			RouteDistinguisher: instance.RouteDistinguisher,
			ImportTargets:      importTargets,
			ExportTargets:      exportTargets,
			ImportRouteMap:     importRouteMap,
			ExportRouteMap:     exportRouteMap,
		})
	}
	return vrfs, extraRouteMaps, nil
}

// Originate only explicit VRF member prefixes for the requested VPN families.
// Redistributing all connected routes would include unmanaged Linux interfaces.
func vpnNetworks(cfg *config.Config, instance *config.RoutingInstance) []netip.Prefix {
	if cfg.Protocols == nil || cfg.Protocols.BGP == nil {
		return nil
	}
	var v4, v6 bool
	for _, group := range cfg.Protocols.BGP.Groups {
		if group != nil {
			v4 = v4 || group.VPNv4
			v6 = v6 || group.VPNv6
		}
	}
	if !v4 && !v6 {
		return nil
	}
	seen := map[netip.Prefix]bool{}
	var networks []netip.Prefix
	for _, ref := range instance.Interfaces {
		name, suffix, tagged := strings.Cut(ref, ".")
		unit := 0
		if tagged {
			n, err := strconv.Atoi(suffix)
			if err != nil {
				continue
			}
			unit = n
		}
		iface := cfg.Interfaces[name]
		if iface == nil || iface.Units[unit] == nil {
			continue
		}
		for af, f := range iface.Units[unit].Family {
			enabled := af == "inet" && v4 || af == "inet6" && v6
			if f == nil || !enabled {
				continue
			}
			for _, cidr := range f.Addresses {
				prefix, err := netip.ParsePrefix(cidr)
				if err != nil || !prefix.Addr().IsGlobalUnicast() || prefix.Bits() == 0 {
					continue
				}
				prefix = prefix.Masked()
				if !seen[prefix] {
					networks = append(networks, prefix)
					seen[prefix] = true
				}
			}
		}
	}
	sort.Slice(networks, func(i, j int) bool { return networks[i].Compare(networks[j]) < 0 })
	return networks
}

func routingInstanceTargets(instance *config.RoutingInstance) ([]string, []string) {
	importSet := make(map[string]bool)
	exportSet := make(map[string]bool)
	if instance.VRFTarget != "" {
		target := stripTargetPrefix(instance.VRFTarget)
		importSet[target] = true
		exportSet[target] = true
	}
	for _, target := range instance.VRFTargetImport {
		importSet[stripTargetPrefix(target)] = true
	}
	for _, target := range instance.VRFTargetExport {
		exportSet[stripTargetPrefix(target)] = true
	}
	return sortedStringSet(importSet), sortedStringSet(exportSet)
}

func stripTargetPrefix(target string) string {
	return strings.TrimPrefix(target, "target:")
}

func sortedStringSet(set map[string]bool) []string {
	values := make([]string, 0, len(set))
	for value := range set {
		if value != "" {
			values = append(values, value)
		}
	}
	sort.Strings(values)
	return values
}

func composeVRFPolicyRouteMap(vrfName, direction string, policyNames []string, routeMaps map[string]RouteMap) (string, []RouteMap, error) {
	if len(policyNames) == 0 {
		return "", nil, nil
	}
	if len(policyNames) == 1 {
		name := policyNames[0]
		if _, ok := routeMaps[name]; !ok {
			return "", nil, fmt.Errorf("routing-instance %s: policy route-map %s not found", vrfName, name)
		}
		return name, nil, nil
	}

	name := syntheticVRFRouteMapName(vrfName, direction)
	routeMap := RouteMap{Name: name}
	seq := 10
	for _, policyName := range policyNames {
		source, ok := routeMaps[policyName]
		if !ok {
			return "", nil, fmt.Errorf("routing-instance %s: policy route-map %s not found", vrfName, policyName)
		}
		entries := append([]RouteMapEntry(nil), source.Entries...)
		sort.Slice(entries, func(i, j int) bool { return entries[i].Seq < entries[j].Seq })
		for _, entry := range entries {
			entry.Seq = seq
			seq += 10
			routeMap.Entries = append(routeMap.Entries, entry)
		}
	}
	return name, []RouteMap{routeMap}, nil
}

func syntheticVRFRouteMapName(vrfName, direction string) string {
	var b strings.Builder
	b.WriteString("ARCA-")
	for _, r := range strings.ToUpper(vrfName) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteRune('-')
		}
	}
	b.WriteString("-VRF-")
	b.WriteString(direction)
	return b.String()
}

func vrfNeedsBGP(importTargets, exportTargets []string, importRouteMap, exportRouteMap string) bool {
	return len(importTargets) > 0 || len(exportTargets) > 0 || importRouteMap != "" || exportRouteMap != ""
}

func vrfHasVPNConfig(vrf VRFConfig) bool {
	return vrfNeedsBGP(vrf.ImportTargets, vrf.ExportTargets, vrf.ImportRouteMap, vrf.ExportRouteMap)
}

func vrfHasBGPConfig(vrf VRFConfig) bool {
	return vrfHasVPNConfig(vrf) || vrf.EVPN != nil
}

func writeVRFEVPNConfig(b *strings.Builder, vrf VRFConfig) error {
	for _, target := range append(append([]string{}, vrf.EVPN.ImportTargets...), vrf.EVPN.ExportTargets...) {
		if !evpnTargetPattern.MatchString(target) {
			return NewInvalidConfigError(fmt.Sprintf("VRF %s: invalid EVPN route-target %s", vrf.Name, target))
		}
	}

	fmt.Fprintf(b, "router bgp %d vrf %s\n", vrf.ASN, vrf.Name)
	for i, networks := range [][]string{vrf.EVPN.IPv4Networks, vrf.EVPN.IPv6Networks} {
		if len(networks) == 0 {
			continue
		}
		fmt.Fprintf(b, " address-family %s unicast\n", []string{"ipv4", "ipv6"}[i])
		for _, network := range networks {
			prefix, err := netip.ParsePrefix(network)
			if err != nil || prefix.Addr().Is6() != (i == 1) || prefix != prefix.Masked() {
				return NewInvalidConfigError(fmt.Sprintf("VRF %s: invalid EVPN network %q", vrf.Name, network))
			}
			fmt.Fprintf(b, "  network %s\n", prefix)
		}
		b.WriteString(" exit-address-family\n")
	}
	b.WriteString(" !\n")
	b.WriteString(" address-family l2vpn evpn\n")
	if vrf.EVPN.AdvertiseIPv4Unicast {
		b.WriteString("  advertise ipv4 unicast\n")
	}
	if vrf.EVPN.AdvertiseIPv6Unicast {
		b.WriteString("  advertise ipv6 unicast\n")
	}
	if len(vrf.EVPN.ImportTargets) > 0 {
		fmt.Fprintf(b, "  route-target import %s\n", strings.Join(vrf.EVPN.ImportTargets, " "))
	}
	if len(vrf.EVPN.ExportTargets) > 0 {
		fmt.Fprintf(b, "  route-target export %s\n", strings.Join(vrf.EVPN.ExportTargets, " "))
	}
	b.WriteString(" exit-address-family\n")
	b.WriteString("!\n")
	return nil
}
