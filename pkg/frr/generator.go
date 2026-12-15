package frr

import (
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"

	"github.com/akam1o/arca-router/pkg/config"
	"github.com/akam1o/arca-router/pkg/vpp"
)

// GenerateFRRConfig generates complete FRR configuration from arca-router configuration.
// It converts arca-router config to FRR format, including interface name conversion.
func GenerateFRRConfig(cfg *config.Config) (*Config, error) {
	if cfg == nil {
		return nil, fmt.Errorf("config is nil")
	}

	if err := cfg.ValidateCore(); err != nil {
		return nil, err
	}
	if err := cfg.ValidateFlowSpec(); err != nil {
		return nil, err
	}
	if err := cfg.ValidateRPKI(); err != nil {
		return nil, err
	}
	// Get hostname from system config (may be empty if system is not configured)
	hostname := ""
	if cfg.System != nil {
		hostname = cfg.System.HostName
	}

	frrConfig := &Config{
		Hostname:         hostname,
		LogFile:          "/var/log/frr/frr.log",
		LogTimestamp:     true,
		InterfaceMapping: make(map[string]string),
	}

	// Build interface mapping (Junos name → Linux name)
	if err := buildInterfaceMapping(cfg, frrConfig); err != nil {
		return nil, NewGenerateError("failed to build interface mapping", err)
	}

	// Convert BFD configuration
	if cfg.Protocols != nil && cfg.Protocols.BFD != nil {
		bfdConfig, err := convertBFDConfig(cfg.Protocols.BFD, frrConfig.InterfaceMapping)
		if err != nil {
			return nil, NewGenerateError("failed to convert BFD configuration", err)
		}
		frrConfig.BFD = bfdConfig
	}

	// Convert BGP configuration
	if cfg.Protocols != nil && cfg.Protocols.BGP != nil {
		bgpConfig, err := convertBGPConfig(cfg, frrConfig.InterfaceMapping)
		if err != nil {
			return nil, NewGenerateError("failed to convert BGP configuration", err)
		}
		frrConfig.BGP = bgpConfig
	}

	// Convert EVPN/VXLAN control-plane configuration
	if err := attachEVPNConfig(cfg, frrConfig); err != nil {
		return nil, NewGenerateError("failed to convert EVPN configuration", err)
	}

	if cfg.Protocols != nil {
		frrConfig.ISIS = cfg.Protocols.ISIS.Clone()
		frrConfig.LDP = cfg.Protocols.LDP.Clone()
	}

	// Convert OSPF configuration
	if cfg.Protocols != nil && cfg.Protocols.OSPF != nil {
		ospfConfig, err := convertOSPFConfig(cfg, cfg.Protocols.OSPF, frrConfig.InterfaceMapping, false)
		if err != nil {
			return nil, NewGenerateError("failed to convert OSPF configuration", err)
		}
		frrConfig.OSPF = ospfConfig
	}

	// Convert OSPFv3 configuration
	if cfg.Protocols != nil && cfg.Protocols.OSPF3 != nil {
		ospf3Config, err := convertOSPFConfig(cfg, cfg.Protocols.OSPF3, frrConfig.InterfaceMapping, true)
		if err != nil {
			return nil, NewGenerateError("failed to convert OSPFv3 configuration", err)
		}
		frrConfig.OSPF3 = ospf3Config
	}

	// Convert VRRP configuration
	if cfg.Protocols != nil && cfg.Protocols.VRRP != nil {
		vrrpConfig, err := convertVRRPConfig(cfg.Protocols.VRRP, frrConfig.InterfaceMapping)
		if err != nil {
			return nil, NewGenerateError("failed to convert VRRP configuration", err)
		}
		frrConfig.VRRP = vrrpConfig
	}

	// Convert static routes
	if cfg.RoutingOptions != nil && len(cfg.RoutingOptions.StaticRoutes) > 0 {
		staticRoutes, err := convertStaticRoutes(cfg.RoutingOptions.StaticRoutes)
		if err != nil {
			return nil, NewGenerateError("failed to convert static routes", err)
		}
		frrConfig.StaticRoutes = staticRoutes
	}

	// Convert policy-options (prefix-lists, route-maps, and AS-path access-lists)
	if cfg.PolicyOptions != nil {
		prefixLists, routeMaps, asPathLists, err := convertPolicyOptions(cfg)
		if err != nil {
			return nil, NewGenerateError("failed to convert policy-options", err)
		}
		if len(cfg.RoutingInstances) > 0 {
			vrfs, extraRouteMaps, err := convertVRFConfigWithPolicyChains(cfg, routeMaps)
			if err != nil {
				return nil, NewGenerateError("failed to convert routing-instance policy chains", err)
			}
			frrConfig.VRFs = vrfs
			routeMaps = append(routeMaps, extraRouteMaps...)
		}
		frrConfig.PrefixLists = prefixLists
		frrConfig.RouteMaps = routeMaps
		frrConfig.ASPathAccessLists = asPathLists
	}

	if len(cfg.RoutingInstances) > 0 && frrConfig.VRFs == nil {
		vrfs, err := convertVRFConfig(cfg, frrConfig.RouteMaps)
		if err != nil {
			return nil, NewGenerateError("failed to convert routing-instances", err)
		}
		frrConfig.VRFs = vrfs
	}

	if frrConfig.BGP != nil {
		frrConfig.BGP.Redistributions = bgpExportRedistributions(frrConfig.BGP, frrConfig.RouteMaps)
	}

	if frrConfig.BGP != nil && frrConfig.BGP.EVPN != nil {
		vrfs, err := applyEVPNToVRFs(frrConfig.BGP.EVPN, frrConfig.VRFs)
		if err != nil {
			return nil, NewGenerateError("failed to apply EVPN L3 VNI configuration to VRFs", err)
		}
		frrConfig.VRFs = vrfs
	}

	return frrConfig, nil
}

// GenerateFRRConfigFile generates the complete FRR configuration file content.
func GenerateFRRConfigFile(frrConfig *Config) (string, error) {
	if frrConfig == nil {
		return "", fmt.Errorf("FRR config is nil")
	}
	if err := validateFRRConfigReferences(frrConfig); err != nil {
		return "", err
	}

	var b strings.Builder

	// Header
	b.WriteString("!\n")
	b.WriteString("! FRR configuration generated by arca-router\n")
	b.WriteString("!\n")

	// Hostname
	if frrConfig.Hostname != "" {
		fmt.Fprintf(&b, "hostname %s\n", frrConfig.Hostname)
	}

	// Logging
	if frrConfig.LogFile != "" {
		fmt.Fprintf(&b, "log file %s\n", frrConfig.LogFile)
	}
	if frrConfig.LogTimestamp {
		b.WriteString("log timestamp precision 3\n")
	}

	b.WriteString("!\n")

	// VRF definitions come first, as in FRR's own running-config. FRR 8.x
	// frr-reload.py otherwise sends "vrf NAME" while still inside a preceding
	// "router bgp" node, where bgpd parses it as "vrf-policy" and fails.
	var vrfRouting string
	if len(frrConfig.VRFs) > 0 {
		vrfConfig, err := GenerateVRFConfig(frrConfig.VRFs)
		if err != nil {
			return "", err
		}
		var definitions string
		definitions, vrfRouting = splitVRFDefinitions(vrfConfig)
		b.WriteString(definitions)
	}

	if frrConfig.hasEthernetSegments() {
		if err := writeEthernetSegments(&b, frrConfig.BGP.EVPN); err != nil {
			return "", err
		}
	}

	// Static routes
	if len(frrConfig.StaticRoutes) > 0 {
		staticConfig, err := GenerateStaticRouteConfig(frrConfig.StaticRoutes)
		if err != nil {
			return "", err
		}
		b.WriteString(staticConfig)
	}

	// Prefix-lists
	if len(frrConfig.PrefixLists) > 0 {
		prefixListConfig, err := GeneratePrefixListConfig(frrConfig.PrefixLists)
		if err != nil {
			return "", err
		}
		b.WriteString(prefixListConfig)
	}

	// AS-path access-lists
	if len(frrConfig.ASPathAccessLists) > 0 {
		asPathConfig, err := GenerateASPathAccessListConfig(frrConfig.ASPathAccessLists)
		if err != nil {
			return "", err
		}
		b.WriteString(asPathConfig)
	}

	// Route-maps
	if len(frrConfig.RouteMaps) > 0 {
		routeMapConfig, err := GenerateRouteMapConfig(frrConfig.RouteMaps, frrConfig.PrefixLists)
		if err != nil {
			return "", err
		}
		b.WriteString(routeMapConfig)
	}

	// BFD configuration
	if frrConfig.BFD != nil {
		bfdConfig, err := GenerateBFDConfig(frrConfig.BFD)
		if err != nil {
			return "", err
		}
		b.WriteString(bfdConfig)
	}

	// BGP configuration
	if frrConfig.BGP != nil {
		bgpConfig, err := GenerateBGPConfig(frrConfig.BGP)
		if err != nil {
			return "", err
		}
		b.WriteString(bgpConfig)
	}

	// OSPF configuration
	if frrConfig.OSPF != nil {
		ospfConfig, err := GenerateOSPFConfig(frrConfig.OSPF)
		if err != nil {
			return "", err
		}
		b.WriteString(ospfConfig)
	}

	// OSPFv3 configuration
	if frrConfig.OSPF3 != nil {
		ospf3Config, err := GenerateOSPFConfig(frrConfig.OSPF3)
		if err != nil {
			return "", err
		}
		b.WriteString(ospf3Config)
	}

	writeCoreConfig(&b, frrConfig)

	// VRRP configuration
	if frrConfig.VRRP != nil {
		vrrpConfig, err := GenerateVRRPConfig(frrConfig.VRRP)
		if err != nil {
			return "", err
		}
		b.WriteString(vrrpConfig)
	}

	b.WriteString(vrfRouting)

	writeInterfaceAnchors(&b, frrConfig.InterfaceMapping)

	// Footer
	b.WriteString("!\n")
	b.WriteString("line vty\n")
	b.WriteString("!\n")
	b.WriteString("end\n")

	return withExplicitNodeExits(b.String()), nil
}

// splitVRFDefinitions separates the top-level "vrf NAME ... exit-vrf" blocks
// of generated VRF configuration from the per-VRF routing blocks.
func splitVRFDefinitions(vrfConfig string) (definitions, routing string) {
	var defs, rest strings.Builder
	inDefinition := false
	for _, line := range strings.SplitAfter(vrfConfig, "\n") {
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "vrf ") {
			inDefinition = true
		}
		if inDefinition {
			defs.WriteString(line)
			if strings.TrimSpace(line) == "exit-vrf" {
				inDefinition = false
			}
			continue
		}
		rest.WriteString(line)
	}
	return defs.String(), rest.String()
}

// writeInterfaceAnchors emits an empty "interface" node for every managed
// interface that has no other FRR configuration. When the last protocol setting
// on an interface is removed, frr-reload.py otherwise runs "no interface X",
// which FRR rejects for active interfaces and turns the whole reload into a
// failure; with the node present it removes only the individual lines.
func writeInterfaceAnchors(b *strings.Builder, mapping map[string]string) {
	written := make(map[string]bool)
	for _, line := range strings.Split(b.String(), "\n") {
		if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "interface" && !strings.HasPrefix(line, " ") {
			written[fields[1]] = true
		}
	}
	names := make([]string, 0, len(mapping))
	for _, linuxName := range mapping {
		if !written[linuxName] {
			names = append(names, linuxName)
			written[linuxName] = true
		}
	}
	sort.Strings(names)
	for _, name := range names {
		fmt.Fprintf(b, "!\ninterface %s\nexit\n", name)
	}
}

// withExplicitNodeExits closes every configuration node with "exit" (or
// keeps the node's own exit-* line). FRR 8.x does not leave a node on "!", so
// for example an "interface X" line after "router ospf6" is parsed as the
// ospf6 "interface IFNAME area" subcommand and the whole file is rejected.
// A line opens a node when the next significant line is indented deeper.
func withExplicitNodeExits(config string) string {
	lines := strings.Split(strings.TrimSuffix(config, "\n"), "\n")
	significant := func(line string) bool {
		trimmed := strings.TrimSpace(line)
		return trimmed != "" && !strings.HasPrefix(trimmed, "!")
	}
	indentOf := func(line string) int {
		return len(line) - len(strings.TrimLeft(line, " "))
	}

	var out []string
	var open []int
	closeTo := func(indent int) {
		for len(open) > 0 && open[len(open)-1] >= indent {
			top := open[len(open)-1]
			open = open[:len(open)-1]
			out = append(out, strings.Repeat(" ", top)+"exit")
		}
	}
	for i, line := range lines {
		if !significant(line) {
			out = append(out, line)
			continue
		}
		indent := indentOf(line)
		if strings.HasPrefix(strings.TrimSpace(line), "exit") {
			// An explicit exit-address-family/exit-vrf closes the innermost
			// open node; exit-vrf is indented under the vrf line it closes.
			if len(open) > 0 && open[len(open)-1] <= indent {
				open = open[:len(open)-1]
			}
			out = append(out, line)
			continue
		}
		closeTo(indent)
		out = append(out, line)
		for _, next := range lines[i+1:] {
			if significant(next) {
				if indentOf(next) > indent {
					open = append(open, indent)
				}
				break
			}
		}
	}
	closeTo(0)
	return strings.Join(out, "\n") + "\n"
}

func validateFRRConfigReferences(frrConfig *Config) error {
	if err := validatePolicyObjects(frrConfig.PrefixLists, frrConfig.RouteMaps); err != nil {
		return err
	}
	if err := validateASPathAccessLists(frrConfig.ASPathAccessLists); err != nil {
		return err
	}
	if err := validateFRRRouteMapReferences(frrConfig); err != nil {
		return err
	}
	return validateRouteMapASPathReferences(frrConfig.RouteMaps, frrConfig.ASPathAccessLists)
}

func validateRouteMapASPathReferences(routeMaps []RouteMap, asPathLists []ASPathAccessList) error {
	asPathListNames := make(map[string]struct{}, len(asPathLists))
	for _, list := range asPathLists {
		if strings.TrimSpace(list.Name) != "" {
			asPathListNames[list.Name] = struct{}{}
		}
	}
	for _, routeMap := range routeMaps {
		for _, entry := range routeMap.Entries {
			if strings.TrimSpace(entry.MatchASPath) == "" {
				continue
			}
			if _, ok := asPathListNames[entry.MatchASPath]; !ok {
				return NewInvalidConfigError(fmt.Sprintf("route-map %s entry %d references unknown AS-path access-list %s", routeMap.Name, entry.Seq, entry.MatchASPath))
			}
		}
	}
	return nil
}

// buildInterfaceMapping creates a mapping from Junos interface names to Linux interface names.
func buildInterfaceMapping(cfg *config.Config, frrConfig *Config) error {
	for junosName, iface := range cfg.Interfaces {
		// VPP owns the aggregate. There is no Linux LCP peer for the
		// bond, so do not emit a nonexistent FRR interface anchor.
		if iface != nil && iface.LACP {
			continue
		}
		linuxName, err := vpp.ConvertJunosToLinuxName(junosName)
		if err != nil {
			return fmt.Errorf("failed to convert interface name %s: %w", junosName, err)
		}
		frrConfig.InterfaceMapping[junosName] = linuxName
	}
	return nil
}

// convertBGPConfig converts arca-router BGP config to FRR BGP config.
func convertBGPConfig(cfg *config.Config, ifaceMapping map[string]string) (*BGPConfig, error) {
	arcaBGP := cfg.Protocols.BGP
	if arcaBGP == nil {
		return nil, nil
	}

	// Get AS number from routing-options
	if cfg.RoutingOptions == nil {
		return nil, fmt.Errorf("BGP requires routing-options to be configured")
	}
	asn := cfg.RoutingOptions.AutonomousSystem
	if asn == 0 {
		return nil, fmt.Errorf("BGP requires autonomous-system to be configured in routing-options")
	}

	frrBGP := &BGPConfig{
		RPKICache:   arcaBGP.RPKICache,
		FlowPeer:    arcaBGP.FlowPeer,
		ASN:         asn,
		RouterID:    cfg.RoutingOptions.RouterID,
		Neighbors:   make([]BGPNeighbor, 0),
		IPv4Unicast: false,
		IPv6Unicast: false,
	}

	// Convert BGP groups and neighbors
	for _, group := range arcaBGP.Groups {
		for _, neighbor := range group.Neighbors {
			frrNeighbor := BGPNeighbor{
				VPNv4:      group.VPNv4,
				VPNv6:      group.VPNv6,
				IP:         neighbor.IP,
				RemoteAS:   neighbor.PeerAS,
				BFD:        neighbor.BFD,
				BFDProfile: neighbor.BFDProfile,
			}

			// Add description (include group name)
			if neighbor.Description != "" {
				frrNeighbor.Description = neighbor.Description
			} else {
				frrNeighbor.Description = fmt.Sprintf("BGP peer in group %s", group.Type)
			}

			// Determine IPv4 or IPv6
			if isIPv6(neighbor.IP) {
				frrNeighbor.IsIPv6 = true
				frrBGP.IPv6Unicast = true
			} else {
				frrBGP.IPv4Unicast = true
			}

			// Convert update-source (local-address)
			// If LocalAddress is an IP, try to find the interface that has this IP
			// If not found, use the IP directly as update-source
			if neighbor.LocalAddress != "" {
				updateSource := neighbor.LocalAddress

				// Try to find interface with this local address
				for junosName, iface := range cfg.Interfaces {
					if hasIPAddress(iface, neighbor.LocalAddress) {
						// Found interface with this IP, use Linux interface name
						if linuxName, ok := ifaceMapping[junosName]; ok {
							updateSource = linuxName
							break
						}
					}
				}

				frrNeighbor.UpdateSource = updateSource
			}

			// Apply route-maps from group's import/export policies
			// Validate that referenced policies exist
			if group.Import != "" {
				if cfg.PolicyOptions == nil || cfg.PolicyOptions.PolicyStatements == nil {
					return nil, fmt.Errorf("BGP group references import policy '%s' but no policy-options are configured", group.Import)
				}
				if _, exists := cfg.PolicyOptions.PolicyStatements[group.Import]; !exists {
					return nil, fmt.Errorf("BGP group references import policy '%s' but policy-statement does not exist", group.Import)
				}
				frrNeighbor.RouteMapIn = group.Import
				frrNeighbor.SoftReconfigurationInbound = cfg.PolicyOptions.PolicyStatements[group.Import].UsesRPKI()
			}
			if group.Export != "" {
				if cfg.PolicyOptions == nil || cfg.PolicyOptions.PolicyStatements == nil {
					return nil, fmt.Errorf("BGP group references export policy '%s' but no policy-options are configured", group.Export)
				}
				if _, exists := cfg.PolicyOptions.PolicyStatements[group.Export]; !exists {
					return nil, fmt.Errorf("BGP group references export policy '%s' but policy-statement does not exist", group.Export)
				}
				frrNeighbor.RouteMapOut = group.Export
			}

			frrBGP.Neighbors = append(frrBGP.Neighbors, frrNeighbor)
		}
	}

	return frrBGP, nil
}

func convertBFDConfig(arcaBFD *config.BFDConfig, ifaceMapping map[string]string) (*BFDConfig, error) {
	if arcaBFD == nil {
		return nil, nil
	}
	frrBFD := &BFDConfig{
		Profiles: make([]BFDProfile, 0, len(arcaBFD.Profiles)),
		Peers:    make([]BFDPeer, 0, len(arcaBFD.Peers)),
	}
	for name, profile := range arcaBFD.Profiles {
		if profile == nil {
			continue
		}
		frrBFD.Profiles = append(frrBFD.Profiles, BFDProfile{
			Name:             name,
			DetectMultiplier: profile.DetectMultiplier,
			ReceiveInterval:  profile.ReceiveInterval,
			TransmitInterval: profile.TransmitInterval,
			EchoMode:         profile.EchoMode,
			PassiveMode:      profile.PassiveMode,
		})
	}
	for address, peer := range arcaBFD.Peers {
		if peer == nil {
			continue
		}
		peerAddress := peer.Address
		if peerAddress == "" {
			peerAddress = address
		}
		frrPeer := BFDPeer{
			Address:          peerAddress,
			LocalAddress:     peer.LocalAddress,
			VRF:              peer.VRF,
			Multihop:         peer.Multihop,
			Profile:          peer.Profile,
			DetectMultiplier: peer.DetectMultiplier,
			ReceiveInterval:  peer.ReceiveInterval,
			TransmitInterval: peer.TransmitInterval,
			EchoMode:         peer.EchoMode,
			PassiveMode:      peer.PassiveMode,
			Shutdown:         peer.Shutdown,
		}
		if peer.Interface != "" {
			linuxName, ok := ifaceMapping[peer.Interface]
			if !ok {
				return nil, fmt.Errorf("BFD peer %s interface %s not found in interface mapping", peerAddress, peer.Interface)
			}
			frrPeer.Interface = linuxName
		}
		frrBFD.Peers = append(frrBFD.Peers, frrPeer)
	}
	if len(frrBFD.Profiles) == 0 && len(frrBFD.Peers) == 0 {
		return nil, nil
	}
	return frrBFD, nil
}

// convertOSPFConfig converts arca-router OSPF config to FRR OSPF config.
func convertOSPFConfig(cfg *config.Config, arcaOSPF *config.OSPFConfig, ifaceMapping map[string]string, isOSPFv3 bool) (*OSPFConfig, error) {
	if arcaOSPF == nil {
		return nil, nil
	}
	label := "OSPF"
	commandPath := "protocols ospf"
	if isOSPFv3 {
		label = "OSPFv3"
		commandPath = "protocols ospf3"
	}

	// Determine router-id priority: protocol router-id > routing-options router-id
	routerID := arcaOSPF.RouterID
	if routerID == "" && cfg.RoutingOptions != nil {
		routerID = cfg.RoutingOptions.RouterID
	}

	if routerID == "" && !isOSPFv3 {
		return nil, fmt.Errorf("%s requires router-id (either in routing-options or %s)", label, commandPath)
	}

	frrOSPF := &OSPFConfig{
		RouterID:   routerID,
		Networks:   make([]OSPFNetwork, 0),
		Interfaces: make([]OSPFInterface, 0),
		IsOSPFv3:   isOSPFv3,
	}

	// Convert OSPF areas and interfaces
	for _, area := range arcaOSPF.Areas {
		for _, iface := range area.Interfaces {
			junosName := iface.Name

			// Convert Junos interface name to Linux name
			linuxName, ok := ifaceMapping[junosName]
			if !ok {
				return nil, fmt.Errorf("%s interface %s not found in interface mapping", label, junosName)
			}

			arcaIface, exists := cfg.Interfaces[junosName]
			if !exists {
				return nil, fmt.Errorf("%s interface %s not found in interfaces configuration", label, junosName)
			}

			if !isOSPFv3 {
				// Add network statements for each IPv4 address on this interface.
				for _, unit := range arcaIface.Units {
					for familyName, family := range unit.Family {
						if familyName != "inet" {
							continue
						}
						for _, addr := range family.Addresses {
							_, ipnet, err := net.ParseCIDR(addr)
							if err != nil {
								continue
							}
							frrOSPF.Networks = append(frrOSPF.Networks, OSPFNetwork{
								Prefix: ipnet.String(),
								AreaID: area.AreaID,
							})
						}
					}
				}
			}

			// Add interface-specific configuration
			frrIface := OSPFInterface{
				Name:       linuxName,
				AreaID:     area.AreaID,
				Passive:    iface.Passive,
				Metric:     iface.Metric,
				BFD:        iface.BFD,
				BFDProfile: iface.BFDProfile,
			}

			// Set priority only if explicitly configured.
			if iface.PrioritySet || iface.Priority != 0 {
				priority := iface.Priority
				frrIface.Priority = &priority
			}

			frrOSPF.Interfaces = append(frrOSPF.Interfaces, frrIface)
		}
	}

	return frrOSPF, nil
}

// convertVRRPConfig converts arca-router VRRP config to FRR VRRP config.
func convertVRRPConfig(arcaVRRP *config.VRRPConfig, ifaceMapping map[string]string) (*VRRPConfig, error) {
	if arcaVRRP == nil || len(arcaVRRP.Groups) == 0 {
		return nil, nil
	}
	frrVRRP := &VRRPConfig{Groups: make([]VRRPGroup, 0, len(arcaVRRP.Groups))}
	for name, group := range arcaVRRP.Groups {
		if group == nil {
			continue
		}
		id, err := strconv.Atoi(name)
		if err != nil || id < 1 || id > 255 {
			return nil, fmt.Errorf("VRRP group %q must be numeric 1-255", name)
		}
		linuxName, ok := ifaceMapping[group.Interface]
		if !ok {
			return nil, fmt.Errorf("VRRP group %s interface %s not found in interface mapping", name, group.Interface)
		}
		frrVRRP.Groups = append(frrVRRP.Groups, VRRPGroup{
			ID:                      id,
			Interface:               linuxName,
			VirtualAddress:          group.VirtualAddress,
			Priority:                group.Priority,
			Preempt:                 group.Preempt,
			AdvertisementIntervalMS: group.AdvertisementIntervalMS,
		})
	}
	if len(frrVRRP.Groups) == 0 {
		return nil, nil
	}
	return frrVRRP, nil
}

// convertStaticRoutes converts arca-router static routes to FRR format.
func convertStaticRoutes(arcaRoutes []*config.StaticRoute) ([]StaticRoute, error) {
	frrRoutes := make([]StaticRoute, 0, len(arcaRoutes))

	for _, route := range arcaRoutes {
		frrRoute := StaticRoute{
			Prefix:      route.Prefix,
			NextHop:     route.NextHop,
			Distance:    route.Distance,
			BFD:         route.BFD,
			BFDProfile:  route.BFDProfile,
			BFDSource:   route.BFDSource,
			BFDMultihop: route.BFDMultihop,
		}

		// Determine IPv4 or IPv6 from prefix
		_, ipnet, err := net.ParseCIDR(route.Prefix)
		if err != nil {
			return nil, fmt.Errorf("invalid static route prefix %s: %w", route.Prefix, err)
		}

		// Check if IPv6
		if ipnet.IP.To4() == nil {
			frrRoute.IsIPv6 = true
		}

		frrRoutes = append(frrRoutes, frrRoute)
	}

	return frrRoutes, nil
}

// hasIPAddress checks if an interface has a specific IP address.
func hasIPAddress(iface *config.Interface, ipAddr string) bool {
	// Parse the target IP
	targetIP := net.ParseIP(ipAddr)
	if targetIP == nil {
		return false
	}

	// Check all units and families
	for _, unit := range iface.Units {
		for familyName, family := range unit.Family {
			if familyName == "inet" || familyName == "inet6" {
				for _, addr := range family.Addresses {
					// Parse CIDR address
					ip, _, err := net.ParseCIDR(addr)
					if err != nil {
						continue
					}
					if ip.Equal(targetIP) {
						return true
					}
				}
			}
		}
	}

	return false
}
