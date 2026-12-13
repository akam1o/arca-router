package frr

import (
	"fmt"
	"net"
	"sort"
	"strings"

	"github.com/akam1o/arca-router/pkg/config"
)

// convertPolicyOptions converts policy-options from arca-router config to FRR format.
// Returns prefix-lists, route-maps, and AS-path access-lists.
func convertPolicyOptions(cfg *config.Config) ([]PrefixList, []RouteMap, []ASPathAccessList, error) {
	if cfg == nil || cfg.PolicyOptions == nil {
		return nil, nil, nil, nil
	}

	// Convert prefix-lists (and get IPv6 split mapping)
	prefixLists, ipv6Mapping, err := convertPrefixLists(cfg.PolicyOptions.PrefixLists)
	if err != nil {
		return nil, nil, nil, err
	}

	// Convert policy-statements to route-maps and AS-path access-lists
	// Pass IPv6 mapping so route-maps can reference both IPv4 and IPv6 variants
	routeMaps, asPathLists, err := convertPolicyStatementsWithMapping(cfg.PolicyOptions.PolicyStatements, ipv6Mapping)
	if err != nil {
		return nil, nil, nil, err
	}
	prefixLists, routeMaps, err = aggregateRouteMapPrefixListMatches(prefixLists, routeMaps)
	if err != nil {
		return nil, nil, nil, err
	}

	return prefixLists, routeMaps, asPathLists, nil
}

// convertPrefixLists converts prefix-lists from config to FRR format.
// If a prefix-list contains both IPv4 and IPv6 prefixes, it will be split into
// two separate prefix-lists: <name> for IPv4 and <name>-v6 for IPv6.
// Returns prefix-lists and a map of original names to their IPv6 variants (if split).
func convertPrefixLists(prefixListsMap map[string]*config.PrefixList) ([]PrefixList, map[string]string, error) {
	if len(prefixListsMap) == 0 {
		return nil, nil, nil
	}

	// Sort map keys for deterministic output
	names := make([]string, 0, len(prefixListsMap))
	for name := range prefixListsMap {
		names = append(names, name)
	}
	sort.Strings(names)

	var frrPrefixLists []PrefixList
	ipv6Mapping := make(map[string]string) // original name -> IPv6 variant name

	for _, name := range names {
		pl := prefixListsMap[name]
		if pl == nil {
			continue
		}

		// Separate IPv4 and IPv6 prefixes
		var ipv4Prefixes []string
		var ipv6Prefixes []string

		for _, prefix := range pl.Prefixes {
			if isIPv6Prefix(prefix) {
				ipv6Prefixes = append(ipv6Prefixes, prefix)
			} else {
				ipv4Prefixes = append(ipv4Prefixes, prefix)
			}
		}

		// Create IPv4 prefix-list if there are IPv4 prefixes
		if len(ipv4Prefixes) > 0 {
			frrPL := PrefixList{
				Name:    name,
				IsIPv6:  false,
				Entries: make([]PrefixListEntry, 0, len(ipv4Prefixes)),
			}

			for i, prefix := range ipv4Prefixes {
				entry := PrefixListEntry{
					Seq:    (i + 1) * 10, // Sequence numbers: 10, 20, 30, ...
					Action: "permit",     // Default to permit
					Prefix: prefix,
				}
				frrPL.Entries = append(frrPL.Entries, entry)
			}

			frrPrefixLists = append(frrPrefixLists, frrPL)
		}

		// Create IPv6 prefix-list if there are IPv6 prefixes
		if len(ipv6Prefixes) > 0 {
			// Use "-v6" suffix for IPv6 variant when mixed
			ipv6Name := name
			if len(ipv4Prefixes) > 0 {
				ipv6Name = name + "-v6"
				ipv6Mapping[name] = ipv6Name
			}

			frrPL := PrefixList{
				Name:    ipv6Name,
				IsIPv6:  true,
				Entries: make([]PrefixListEntry, 0, len(ipv6Prefixes)),
			}

			for i, prefix := range ipv6Prefixes {
				entry := PrefixListEntry{
					Seq:    (i + 1) * 10, // Sequence numbers: 10, 20, 30, ...
					Action: "permit",     // Default to permit
					Prefix: prefix,
				}
				frrPL.Entries = append(frrPL.Entries, entry)
			}

			frrPrefixLists = append(frrPrefixLists, frrPL)
		}
	}

	return frrPrefixLists, ipv6Mapping, nil
}

// convertPolicyStatements converts policy-statements to FRR route-maps and AS-path access-lists.
func convertPolicyStatements(policyStatementsMap map[string]*config.PolicyStatement) ([]RouteMap, []ASPathAccessList, error) {
	return convertPolicyStatementsWithMapping(policyStatementsMap, nil)
}

// convertPolicyStatementsWithMapping converts policy-statements with IPv6 prefix-list mapping.
func convertPolicyStatementsWithMapping(policyStatementsMap map[string]*config.PolicyStatement, ipv6Mapping map[string]string) ([]RouteMap, []ASPathAccessList, error) {
	if len(policyStatementsMap) == 0 {
		return nil, nil, nil
	}

	// Sort map keys for deterministic output
	names := make([]string, 0, len(policyStatementsMap))
	for name := range policyStatementsMap {
		names = append(names, name)
	}
	sort.Strings(names)

	var frrRouteMaps []RouteMap
	var asPathLists []ASPathAccessList
	asPathCounter := 1 // Counter for generating AS-path list names

	for _, name := range names {
		ps := policyStatementsMap[name]
		if ps == nil {
			continue
		}

		frrRM := RouteMap{
			Name:    name,
			Entries: make([]RouteMapEntry, 0, len(ps.Terms)),
		}

		// Convert each term to a route-map entry
		for i, term := range ps.Terms {
			if term == nil {
				continue
			}

			entry := RouteMapEntry{
				Seq: (i + 1) * 10, // Sequence numbers: 10, 20, 30, ...
			}

			// Determine action (permit or deny based on accept/reject)
			if term.Then != nil && term.Then.Accept != nil {
				if *term.Then.Accept {
					entry.Action = "permit"
				} else {
					entry.Action = "deny"
				}
			} else {
				// Default to permit if no explicit action
				entry.Action = "permit"
			}

			// Convert match conditions
			if term.From != nil {
				entry.ValidationState = term.From.ValidationState
				if len(term.From.PrefixLists) > 0 {
					// Expand prefix-list references to include IPv6 variants if they exist
					expandedLists := make([]string, 0, len(term.From.PrefixLists)*2)
					for _, plName := range term.From.PrefixLists {
						expandedLists = append(expandedLists, plName)
						// If this prefix-list was split, also reference the IPv6 variant
						if ipv6Variant, exists := ipv6Mapping[plName]; exists {
							expandedLists = append(expandedLists, ipv6Variant)
						}
					}
					entry.MatchPrefixLists = expandedLists
				}
				if term.From.Protocol != "" {
					entry.MatchProtocol = frrSourceProtocol(term.From.Protocol)
				}
				if term.From.Neighbor != "" {
					entry.MatchNeighbor = term.From.Neighbor
				}
				if term.From.ASPath != "" {
					// Generate AS-path access-list from regex
					asPathListName := fmt.Sprintf("AS-PATH-%d", asPathCounter)
					asPathCounter++

					asPathList := ASPathAccessList{
						Name: asPathListName,
						Entries: []ASPathAccessListEntry{
							{
								Seq:    10,
								Action: "permit",
								Regex:  term.From.ASPath,
							},
						},
					}
					asPathLists = append(asPathLists, asPathList)

					// Reference the generated AS-path list in route-map
					entry.MatchASPath = asPathListName
				}
			}

			// Convert actions
			if term.Then != nil {
				if term.Then.LocalPreference != nil {
					entry.SetLocalPreference = term.Then.LocalPreference
				}
				if term.Then.Community != "" {
					entry.SetCommunity = term.Then.Community
				}
			}

			frrRM.Entries = append(frrRM.Entries, entry)
		}

		frrRouteMaps = append(frrRouteMaps, frrRM)
	}

	return frrRouteMaps, asPathLists, nil
}

func aggregateRouteMapPrefixListMatches(prefixLists []PrefixList, routeMaps []RouteMap) ([]PrefixList, []RouteMap, error) {
	if len(routeMaps) == 0 {
		return prefixLists, routeMaps, nil
	}
	prefixListByName := make(map[string]PrefixList, len(prefixLists))
	for _, list := range prefixLists {
		prefixListByName[list.Name] = list
	}

	aggregatedPrefixLists := append([]PrefixList(nil), prefixLists...)
	normalizedRouteMaps := append([]RouteMap(nil), routeMaps...)
	for routeMapIndex := range normalizedRouteMaps {
		routeMap := &normalizedRouteMaps[routeMapIndex]
		routeMap.Entries = append([]RouteMapEntry(nil), routeMap.Entries...)
		for entryIndex := range routeMap.Entries {
			entry := &routeMap.Entries[entryIndex]
			if len(entry.MatchPrefixLists) == 0 {
				continue
			}
			ipv4Names, ipv6Names, err := splitRouteMapPrefixListFamilies(routeMap.Name, entry.Seq, entry.MatchPrefixLists, prefixListByName)
			if err != nil {
				return nil, nil, err
			}
			if len(entry.MatchPrefixLists) == 1 {
				entry.MatchPrefixLists = append(ipv4Names, ipv6Names...)
				continue
			}
			var normalized []string
			if len(ipv4Names) > 1 {
				listName := uniqueAggregatePrefixListName(aggregateRouteMapPrefixListName(routeMap.Name, entry.Seq, false), prefixListByName)
				list := aggregatePrefixLists(listName, false, ipv4Names, prefixListByName)
				aggregatedPrefixLists = append(aggregatedPrefixLists, list)
				prefixListByName[list.Name] = list
				normalized = append(normalized, list.Name)
			} else {
				normalized = append(normalized, ipv4Names...)
			}
			if len(ipv6Names) > 1 {
				listName := uniqueAggregatePrefixListName(aggregateRouteMapPrefixListName(routeMap.Name, entry.Seq, true), prefixListByName)
				list := aggregatePrefixLists(listName, true, ipv6Names, prefixListByName)
				aggregatedPrefixLists = append(aggregatedPrefixLists, list)
				prefixListByName[list.Name] = list
				normalized = append(normalized, list.Name)
			} else {
				normalized = append(normalized, ipv6Names...)
			}
			entry.MatchPrefixLists = normalized
		}
	}
	return aggregatedPrefixLists, normalizedRouteMaps, nil
}

func splitRouteMapPrefixListFamilies(routeMapName string, seq int, names []string, prefixListByName map[string]PrefixList) ([]string, []string, error) {
	var ipv4Names []string
	var ipv6Names []string
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if seen[name] {
			continue
		}
		seen[name] = true
		list, ok := prefixListByName[name]
		if !ok {
			return nil, nil, fmt.Errorf("route-map %s entry %d references unknown prefix-list %s", routeMapName, seq, name)
		}
		if list.IsIPv6 {
			ipv6Names = append(ipv6Names, name)
			continue
		}
		ipv4Names = append(ipv4Names, name)
	}
	return ipv4Names, ipv6Names, nil
}

func aggregatePrefixLists(name string, ipv6 bool, sourceNames []string, prefixListByName map[string]PrefixList) PrefixList {
	list := PrefixList{Name: name, IsIPv6: ipv6}
	seen := make(map[string]bool)
	for _, sourceName := range sourceNames {
		source := prefixListByName[sourceName]
		entries := append([]PrefixListEntry(nil), source.Entries...)
		sort.Slice(entries, func(i, j int) bool { return entries[i].Seq < entries[j].Seq })
		for _, entry := range entries {
			key := entry.Action + "\x00" + entry.Prefix
			if seen[key] {
				continue
			}
			seen[key] = true
			list.Entries = append(list.Entries, PrefixListEntry{
				Seq:    (len(list.Entries) + 1) * 10,
				Action: entry.Action,
				Prefix: entry.Prefix,
			})
		}
	}
	return list
}

func uniqueAggregatePrefixListName(base string, prefixListByName map[string]PrefixList) string {
	if _, exists := prefixListByName[base]; !exists {
		return base
	}
	for i := 2; ; i++ {
		name := fmt.Sprintf("%s-%d", base, i)
		if _, exists := prefixListByName[name]; !exists {
			return name
		}
	}
}

func aggregateRouteMapPrefixListName(routeMapName string, seq int, ipv6 bool) string {
	family := "V4"
	if ipv6 {
		family = "V6"
	}
	var b strings.Builder
	b.WriteString("ARCA-")
	wrote := false
	for _, r := range strings.ToUpper(routeMapName) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			wrote = true
			continue
		}
		if wrote {
			b.WriteRune('-')
		}
	}
	if !wrote {
		b.WriteString("ROUTE-MAP")
	}
	return fmt.Sprintf("%s-%d-%s", strings.TrimRight(b.String(), "-"), seq, family)
}

func frrSourceProtocol(protocol string) string {
	switch protocol {
	case "direct":
		return "connected"
	case "ospf3":
		return "ospf6"
	default:
		return protocol
	}
}

// GeneratePrefixListConfig generates FRR prefix-list configuration.
func GeneratePrefixListConfig(prefixLists []PrefixList) (string, error) {
	if len(prefixLists) == 0 {
		return "", nil
	}
	if err := validatePolicyObjects(prefixLists, nil); err != nil {
		return "", err
	}

	var b strings.Builder

	for _, pl := range prefixLists {
		prefix := "ip"
		if pl.IsIPv6 {
			prefix = "ipv6"
		}

		for _, entry := range pl.Entries {
			fmt.Fprintf(&b, "%s prefix-list %s seq %d %s %s\n",
				prefix, pl.Name, entry.Seq, entry.Action, entry.Prefix)
		}
		b.WriteString("!\n")
	}

	return b.String(), nil
}

// GenerateRouteMapConfig generates FRR route-map configuration.
// Takes prefix-lists parameter to determine IPv4 vs IPv6 for match statements.
func GenerateRouteMapConfig(routeMaps []RouteMap, prefixLists []PrefixList) (string, error) {
	if len(routeMaps) == 0 {
		return "", nil
	}
	if err := validatePolicyObjects(prefixLists, routeMaps); err != nil {
		return "", err
	}

	// Build map of prefix-list names to IPv6 flag
	plMap := make(map[string]bool)
	for _, pl := range prefixLists {
		plMap[pl.Name] = pl.IsIPv6
	}

	var b strings.Builder

	for _, rm := range routeMaps {
		for _, entry := range rm.Entries {
			fmt.Fprintf(&b, "route-map %s %s %d\n", rm.Name, entry.Action, entry.Seq)

			// Match conditions
			if len(entry.MatchPrefixLists) > 0 {
				for _, plName := range entry.MatchPrefixLists {
					// Determine if this is IPv4 or IPv6 prefix-list
					ipVersion := "ip"
					if isIPv6, found := plMap[plName]; found && isIPv6 {
						ipVersion = "ipv6"
					}
					fmt.Fprintf(&b, " match %s address prefix-list %s\n", ipVersion, plName)
				}
			}

			if entry.MatchProtocol != "" {
				fmt.Fprintf(&b, " match source-protocol %s\n", entry.MatchProtocol)
			}

			if entry.MatchNeighbor != "" {
				fmt.Fprintf(&b, " match peer %s\n", entry.MatchNeighbor)
			}

			if state := entry.ValidationState; state != "" {
				if !config.ValidOriginState(state) {
					return "", fmt.Errorf("invalid RPKI validation state %q", state)
				}
				if state == "unknown" {
					state = "notfound"
				}
				fmt.Fprintf(&b, " match rpki %s\n", state)
			}
			if entry.MatchASPath != "" {
				fmt.Fprintf(&b, " match as-path %s\n", entry.MatchASPath)
			}

			// Set actions
			if entry.SetLocalPreference != nil {
				fmt.Fprintf(&b, " set local-preference %d\n", *entry.SetLocalPreference)
			}

			if entry.SetCommunity != "" {
				fmt.Fprintf(&b, " set community %s\n", entry.SetCommunity)
			}

			b.WriteString("!\n")
		}
	}

	return b.String(), nil
}

func validatePolicyObjects(prefixLists []PrefixList, routeMaps []RouteMap) error {
	prefixListNames := make(map[string]struct{}, len(prefixLists))
	prefixListKeys := make(map[string]struct{}, len(prefixLists))
	for _, list := range prefixLists {
		if strings.TrimSpace(list.Name) == "" {
			return NewInvalidConfigError("prefix-list name is required")
		}
		key := prefixListKey(list.Name, list.IsIPv6)
		if _, ok := prefixListKeys[key]; ok {
			return NewInvalidConfigError(fmt.Sprintf("prefix-list %s is duplicated", list.Name))
		}
		prefixListKeys[key] = struct{}{}
		prefixListNames[list.Name] = struct{}{}

		sequences := make(map[int]struct{}, len(list.Entries))
		for _, entry := range list.Entries {
			if entry.Seq <= 0 {
				return NewInvalidConfigError(fmt.Sprintf("prefix-list %s entry sequence must be positive", list.Name))
			}
			if _, ok := sequences[entry.Seq]; ok {
				return NewInvalidConfigError(fmt.Sprintf("prefix-list %s entry %d is duplicated", list.Name, entry.Seq))
			}
			sequences[entry.Seq] = struct{}{}
			if !validPolicyAction(entry.Action) {
				return NewInvalidConfigError(fmt.Sprintf("prefix-list %s entry %d has invalid action %s", list.Name, entry.Seq, entry.Action))
			}
			_, prefixNet, err := net.ParseCIDR(entry.Prefix)
			if err != nil {
				return NewInvalidConfigError(fmt.Sprintf("prefix-list %s entry %d has invalid prefix %s", list.Name, entry.Seq, entry.Prefix))
			}
			prefixIPv6 := prefixNet.IP.To4() == nil
			if prefixIPv6 != list.IsIPv6 {
				return NewInvalidConfigError(fmt.Sprintf("prefix-list %s entry %d address family does not match configured address family", list.Name, entry.Seq))
			}
		}
	}

	routeMapNames := make(map[string]struct{}, len(routeMaps))
	for _, routeMap := range routeMaps {
		if strings.TrimSpace(routeMap.Name) == "" {
			return NewInvalidConfigError("route-map name is required")
		}
		if _, ok := routeMapNames[routeMap.Name]; ok {
			return NewInvalidConfigError(fmt.Sprintf("route-map %s is duplicated", routeMap.Name))
		}
		routeMapNames[routeMap.Name] = struct{}{}

		sequences := make(map[int]struct{}, len(routeMap.Entries))
		for _, entry := range routeMap.Entries {
			if entry.Seq <= 0 {
				return NewInvalidConfigError(fmt.Sprintf("route-map %s entry sequence must be positive", routeMap.Name))
			}
			if _, ok := sequences[entry.Seq]; ok {
				return NewInvalidConfigError(fmt.Sprintf("route-map %s entry %d is duplicated", routeMap.Name, entry.Seq))
			}
			sequences[entry.Seq] = struct{}{}
			if !validPolicyAction(entry.Action) {
				return NewInvalidConfigError(fmt.Sprintf("route-map %s entry %d has invalid action %s", routeMap.Name, entry.Seq, entry.Action))
			}
			for _, prefixList := range entry.MatchPrefixLists {
				if strings.TrimSpace(prefixList) == "" {
					return NewInvalidConfigError(fmt.Sprintf("route-map %s entry %d references empty prefix-list", routeMap.Name, entry.Seq))
				}
				if _, ok := prefixListNames[prefixList]; !ok {
					return NewInvalidConfigError(fmt.Sprintf("route-map %s entry %d references unknown prefix-list %s", routeMap.Name, entry.Seq, prefixList))
				}
			}
			if entry.MatchNeighbor != "" && net.ParseIP(entry.MatchNeighbor) == nil {
				return NewInvalidConfigError(fmt.Sprintf("route-map %s entry %d has invalid peer match %s", routeMap.Name, entry.Seq, entry.MatchNeighbor))
			}
		}
	}
	return nil
}

func prefixListKey(name string, isIPv6 bool) string {
	return fmt.Sprintf("%t\x00%s", isIPv6, name)
}

func validateASPathAccessLists(asPathLists []ASPathAccessList) error {
	names := make(map[string]struct{}, len(asPathLists))
	for _, list := range asPathLists {
		if strings.TrimSpace(list.Name) == "" {
			return NewInvalidConfigError("AS-path access-list name is required")
		}
		if _, ok := names[list.Name]; ok {
			return NewInvalidConfigError(fmt.Sprintf("AS-path access-list %s is duplicated", list.Name))
		}
		names[list.Name] = struct{}{}

		sequences := make(map[int]struct{}, len(list.Entries))
		for _, entry := range list.Entries {
			if entry.Seq <= 0 {
				return NewInvalidConfigError(fmt.Sprintf("AS-path access-list %s entry sequence must be positive", list.Name))
			}
			if _, ok := sequences[entry.Seq]; ok {
				return NewInvalidConfigError(fmt.Sprintf("AS-path access-list %s entry %d is duplicated", list.Name, entry.Seq))
			}
			sequences[entry.Seq] = struct{}{}
			if !validPolicyAction(entry.Action) {
				return NewInvalidConfigError(fmt.Sprintf("AS-path access-list %s entry %d has invalid action %s", list.Name, entry.Seq, entry.Action))
			}
			if strings.TrimSpace(entry.Regex) == "" {
				return NewInvalidConfigError(fmt.Sprintf("AS-path access-list %s entry %d regex is required", list.Name, entry.Seq))
			}
		}
	}
	return nil
}

// GenerateASPathAccessListConfig generates FRR AS-path access-list configuration.
func GenerateASPathAccessListConfig(asPathLists []ASPathAccessList) (string, error) {
	if len(asPathLists) == 0 {
		return "", nil
	}
	if err := validateASPathAccessLists(asPathLists); err != nil {
		return "", err
	}

	var b strings.Builder

	for _, apl := range asPathLists {
		for _, entry := range apl.Entries {
			fmt.Fprintf(&b, "bgp as-path access-list %s seq %d %s %s\n",
				apl.Name, entry.Seq, entry.Action, entry.Regex)
		}
		b.WriteString("!\n")
	}

	return b.String(), nil
}

// isIPv6Prefix checks if a prefix is IPv6.
func isIPv6Prefix(prefix string) bool {
	// Parse CIDR
	ip, _, err := net.ParseCIDR(prefix)
	if err != nil {
		return false
	}
	return ip.To4() == nil
}

func validPolicyAction(action string) bool {
	return action == "permit" || action == "deny"
}

func validateFRRRouteMapReferences(cfg *Config) error {
	if cfg == nil {
		return nil
	}
	routeMaps := make(map[string]struct{}, len(cfg.RouteMaps))
	for _, routeMap := range cfg.RouteMaps {
		if strings.TrimSpace(routeMap.Name) == "" {
			return NewInvalidConfigError("route-map name is required")
		}
		routeMaps[routeMap.Name] = struct{}{}
	}
	if cfg.BGP != nil {
		for _, neighbor := range cfg.BGP.Neighbors {
			if err := validateRouteMapReference(routeMaps, fmt.Sprintf("BGP neighbor %s import", neighbor.IP), neighbor.RouteMapIn); err != nil {
				return err
			}
			if err := validateRouteMapReference(routeMaps, fmt.Sprintf("BGP neighbor %s export", neighbor.IP), neighbor.RouteMapOut); err != nil {
				return err
			}
		}
	}
	for _, vrf := range cfg.VRFs {
		if err := validateRouteMapReference(routeMaps, fmt.Sprintf("VRF %s import", vrf.Name), vrf.ImportRouteMap); err != nil {
			return err
		}
		if err := validateRouteMapReference(routeMaps, fmt.Sprintf("VRF %s export", vrf.Name), vrf.ExportRouteMap); err != nil {
			return err
		}
	}
	return nil
}

func validateRouteMapReference(routeMaps map[string]struct{}, context, name string) error {
	if name == "" {
		return nil
	}
	if _, ok := routeMaps[name]; !ok {
		return NewInvalidConfigError(fmt.Sprintf("%s references unknown route-map %s", context, name))
	}
	return nil
}
