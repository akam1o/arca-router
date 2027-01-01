package config

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"unicode"
)

const redactedSecretValue = "<redacted>"

// ContainsRedactedSecretValue reports whether serialized config text contains
// the reserved marker used in place of credential material.
func ContainsRedactedSecretValue(text string) bool {
	for _, line := range strings.Split(text, "\n") {
		if IsRedactedSecretLine(line) {
			return true
		}
	}
	return false
}

// IsRedactedSecretLine reports whether a serialized set-command line contains
// the reserved redacted marker in a secret-bearing field.
func IsRedactedSecretLine(line string) bool {
	fields := strings.Fields(strings.TrimSpace(strings.TrimSuffix(line, "\r")))
	if len(fields) >= 4 &&
		fields[0] == "set" &&
		fields[1] == "snmp" &&
		fields[2] == "community" {
		return isRedactedSecretToken(fields[3])
	}
	if len(fields) == 0 || !isRedactedSecretToken(fields[len(fields)-1]) {
		return false
	}
	if len(fields) == 8 &&
		fields[0] == "set" &&
		fields[1] == "system" &&
		fields[2] == "login" &&
		fields[3] == "user" &&
		fields[5] == "authentication" &&
		fields[6] == "encrypted-password" {
		return true
	}
	// Listings written before 1.8.
	if len(fields) == 6 &&
		fields[0] == "set" &&
		fields[1] == "system" &&
		fields[2] == "services" &&
		fields[3] == "snmp" &&
		fields[4] == "community" {
		return true
	}
	if len(fields) == 7 &&
		fields[0] == "set" &&
		fields[1] == "security" &&
		fields[2] == "users" &&
		fields[3] == "user" &&
		fields[5] == "password" {
		return true
	}
	return false
}

func isRedactedSecretToken(token string) bool {
	return strings.Trim(token, `"'`) == redactedSecretValue
}

type serializeOptions struct {
	RedactSecrets bool
}

// EscapeValue escapes a scalar value for safe use in set-command text.
func EscapeValue(s string) string {
	if s == "" || needsQuotedValue(s) {
		s = strings.ReplaceAll(s, "\\", "\\\\")
		s = strings.ReplaceAll(s, "\n", "\\n")
		s = strings.ReplaceAll(s, "\t", "\\t")
		s = strings.ReplaceAll(s, "\"", "\\\"")
		return `"` + s + `"`
	}
	return s
}

func needsQuotedValue(s string) bool {
	for _, ch := range s {
		if unicode.IsSpace(ch) || ch == '"' || ch == '\'' || ch == '\\' || !isWordChar(ch) {
			return true
		}
	}
	return false
}

// ToSetCommands serializes Config into deterministic Junos-style set commands.
// It panics if sensitive value protection fails; callers that can return errors
// should use ToSetCommandsWithError.
func ToSetCommands(cfg *Config) string {
	text, err := ToSetCommandsWithError(cfg)
	if err != nil {
		panic(fmt.Sprintf("failed to serialize config: %v", err))
	}
	return text
}

// ToSetCommandsWithError serializes Config into deterministic Junos-style set
// commands and reports sensitive value protection failures.
func ToSetCommandsWithError(cfg *Config) (string, error) {
	return toSetCommandsWithError(cfg, serializeOptions{})
}

// ToSetCommandsRedactedWithError serializes Config into deterministic set
// commands with credential material replaced by a non-round-trippable marker.
func ToSetCommandsRedactedWithError(cfg *Config) (string, error) {
	return toSetCommandsWithError(cfg, serializeOptions{RedactSecrets: true})
}

func toSetCommandsWithError(cfg *Config, opts serializeOptions) (string, error) {
	if cfg == nil {
		return "", nil
	}

	var b strings.Builder

	if cfg.System != nil && cfg.System.HostName != "" {
		writeLine(&b, "set system host-name %s", EscapeValue(cfg.System.HostName))
	}
	if cfg.System != nil && cfg.System.ConfigurationDatabase != nil {
		db := cfg.System.ConfigurationDatabase
		if err := db.Validate(); err != nil {
			return "", err
		}
		writeLine(&b, "set system configuration-database max-configurations %d", db.MaxConfigurations)
	}
	if err := writeLogin(&b, cfg.Security, opts); err != nil {
		return "", err
	}
	writeSystemServices(&b, cfg.System)
	writeNETCONF(&b, cfg.Security)
	writeSNMP(&b, cfg.System, opts)

	writeChassis(&b, cfg.Chassis)
	writeInterfaces(&b, cfg.Interfaces)
	cfg.Firewall.write(&b)
	if n := cfg.NAT64; n != nil {
		if n.Inside != "" {
			writeLine(&b, "set forwarding-options nat64 inside-interface %s", n.Inside)
		}
		if n.Outside != "" {
			writeLine(&b, "set forwarding-options nat64 outside-interface %s", n.Outside)
		}
		for _, a := range n.Pool {
			writeLine(&b, "set forwarding-options nat64 pool-address %s", a)
		}
		if n.UDPTimeout != 0 {
			writeLine(&b, "set forwarding-options nat64 udp-timeout %d", n.UDPTimeout)
		}
	}
	if n := cfg.NAT44; n != nil {
		if n.Inside != "" {
			writeLine(&b, "set forwarding-options nat44 inside-interface %s", n.Inside)
		}
		if n.Outside != "" {
			writeLine(&b, "set forwarding-options nat44 outside-interface %s", n.Outside)
		}
		for _, a := range n.Pool {
			writeLine(&b, "set forwarding-options nat44 pool-address %s", a)
		}
		if n.Sessions != 0 {
			writeLine(&b, "set forwarding-options nat44 session-limit %d", n.Sessions)
		}
		if n.UDPTimeout != 0 {
			writeLine(&b, "set forwarding-options nat44 udp-timeout %d", n.UDPTimeout)
		}
	}
	if f := cfg.IPFIX; f != nil {
		writeLine(&b, "set forwarding-options ipfix source-address %s", f.Source)
		writeLine(&b, "set forwarding-options ipfix collector-address %s", f.Collector)
		writeLine(&b, "set forwarding-options ipfix collector-port %d", f.Port)
		for _, name := range slices.Sorted(maps.Keys(f.Interfaces)) {
			if family := f.Interfaces[name]; family == "inet" {
				writeLine(&b, "set forwarding-options ipfix interface %s", name)
			} else {
				writeLine(&b, "set forwarding-options ipfix interface %s family %s", name, family)
			}
		}
	}
	writeRoutingOptions(&b, cfg.RoutingOptions)
	writeRoutingInstances(&b, cfg.RoutingInstances)
	writeProtocols(&b, cfg.Protocols)
	writePolicyOptions(&b, cfg.PolicyOptions)
	writeClassOfService(&b, cfg.ClassOfService)
	writeSecurity(&b, cfg.Security)

	return b.String(), nil
}

func writeSystemServices(b *strings.Builder, system *SystemConfig) {
	if system == nil || system.Services == nil {
		return
	}
	if web := system.Services.WebUI; web != nil {
		if web.Enabled {
			writeLine(b, "set system services web-ui enabled true")
		}
		if web.ListenAddress != "" {
			writeLine(b, "set system services web-ui listen-address %s", EscapeValue(web.ListenAddress))
		}
		if web.Port != 0 {
			writeLine(b, "set system services web-ui port %d", web.Port)
		}
	}
	if prometheus := system.Services.Prometheus; prometheus != nil {
		if prometheus.Enabled {
			writeLine(b, "set system services prometheus enabled true")
		}
		if prometheus.ListenAddress != "" {
			writeLine(b, "set system services prometheus listen-address %s", EscapeValue(prometheus.ListenAddress))
		}
		if prometheus.Port != 0 {
			writeLine(b, "set system services prometheus port %d", prometheus.Port)
		}
	}
}

// writeSNMP writes the SNMP agent. The stanza enables the agent by being
// present, so a disabled agent that keeps settings needs "disable".
func writeSNMP(b *strings.Builder, system *SystemConfig, opts serializeOptions) {
	if system == nil || system.Services == nil || system.Services.SNMP == nil {
		return
	}
	snmp := system.Services.SNMP
	configured := snmp.ListenAddress != "" || snmp.Port != 0 || snmp.Community != ""
	switch {
	case !snmp.Enabled && configured:
		writeLine(b, "set snmp disable")
	case snmp.Enabled && !configured:
		writeLine(b, "set snmp")
	}
	if snmp.Community != "" {
		community := snmp.Community
		if opts.RedactSecrets {
			community = redactedSecretValue
		}
		writeLine(b, "set snmp community %s authorization read-only", EscapeValue(community))
	}
	if snmp.ListenAddress != "" {
		writeLine(b, "set snmp listen-address %s", EscapeValue(snmp.ListenAddress))
	}
	if snmp.Port != 0 {
		writeLine(b, "set snmp port %d", snmp.Port)
	}
}

// writeNETCONF writes the NETCONF over SSH service, which is enabled by being
// present. A listener without an explicit state follows its settings.
func writeNETCONF(b *strings.Builder, sec *SecurityConfig) {
	if sec == nil || sec.NETCONF == nil || sec.NETCONF.SSH == nil {
		return
	}
	ssh := sec.NETCONF.SSH
	configured := ssh.ListenAddress != "" || ssh.Port != 0
	switch {
	case ssh.EnabledSet && !ssh.Enabled:
		writeLine(b, "set system services netconf ssh disable")
	case ssh.Enabled && !configured:
		writeLine(b, "set system services netconf ssh")
	}
	if ssh.ListenAddress != "" {
		writeLine(b, "set system services netconf ssh listen-address %s", EscapeValue(ssh.ListenAddress))
	}
	if ssh.Port != 0 {
		writeLine(b, "set system services netconf ssh port %d", ssh.Port)
	}
}

func writeLogin(b *strings.Builder, sec *SecurityConfig, opts serializeOptions) error {
	if sec == nil {
		return nil
	}
	for _, username := range sortedKeys(sec.Users) {
		user := sec.Users[username]
		if user == nil {
			continue
		}
		base := "set system login user " + username
		if user.Role != "" {
			writeLine(b, "%s class %s", base, LoginClassForRole(user.Role))
		}
		if user.Password != "" {
			password := redactedSecretValue
			if !opts.RedactSecrets {
				var err error
				password, err = NormalizePasswordForStorage(user.Password)
				if err != nil {
					return fmt.Errorf("protect password for user %s: %w", username, err)
				}
			}
			writeLine(b, "%s authentication encrypted-password %s", base, EscapeValue(password))
		}
		if user.SSHKey != "" {
			writeLine(b, "%s authentication %s %s", base, SSHKeyStatement(user.SSHKey), EscapeValue(user.SSHKey))
		}
	}
	return nil
}

func writeChassis(b *strings.Builder, chassis *ChassisConfig) {
	if chassis == nil || chassis.Cluster == nil {
		return
	}
	cluster := chassis.Cluster
	if cluster.Enabled {
		writeLine(b, "set chassis cluster enabled true")
	}
	for _, name := range sortedKeys(cluster.Nodes) {
		node := cluster.Nodes[name]
		if node == nil {
			continue
		}
		if node.Address != "" {
			writeLine(b, "set chassis cluster node %s address %s", name, node.Address)
		}
		if node.Priority != 0 {
			writeLine(b, "set chassis cluster node %s priority %d", name, node.Priority)
		}
	}
	if cluster.Sync != nil && cluster.Sync.Etcd != nil {
		endpoints := append([]string(nil), cluster.Sync.Etcd.Endpoints...)
		sort.Strings(endpoints)
		for _, endpoint := range endpoints {
			writeLine(b, "set chassis cluster sync etcd endpoint %s", EscapeValue(endpoint))
		}
	}
}

func writeLine(b *strings.Builder, format string, args ...interface{}) {
	_, _ = fmt.Fprintf(b, format+"\n", args...)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedInts[V any](m map[int]V) []int {
	keys := make([]int, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	return keys
}

func writeInterfaces(b *strings.Builder, interfaces map[string]*Interface) {
	for _, name := range sortedKeys(interfaces) {
		iface := interfaces[name]
		if iface == nil {
			continue
		}
		if iface.Description != "" {
			writeLine(b, "set interfaces %s description %s", name, EscapeValue(iface.Description))
		}
		if iface.Aggregate != "" {
			writeLine(b, "set interfaces %s gigether-options 802.3ad %s", name, iface.Aggregate)
		}
		if iface.LACP {
			writeLine(b, "set interfaces %s aggregated-ether-options lacp %s", name, iface.LACPMode())
		}
		for _, unitNum := range sortedInts(iface.Units) {
			unit := iface.Units[unitNum]
			if unit == nil {
				continue
			}
			if unit.VLANID != 0 {
				writeLine(b, "set interfaces %s unit %d vlan-id %d", name, unitNum, unit.VLANID)
			}
			for _, familyName := range sortedKeys(unit.Family) {
				family := unit.Family[familyName]
				if family == nil {
					continue
				}
				if family.Input != "" {
					writeLine(b, "set interfaces %s unit %d family %s filter input %s", name, unitNum, familyName, family.Input)
				}
				if family.Output != "" {
					writeLine(b, "set interfaces %s unit %d family %s filter output %s", name, unitNum, familyName, family.Output)
				}
				addresses := append([]string(nil), family.Addresses...)
				sort.Strings(addresses)
				for _, addr := range addresses {
					writeLine(b, "set interfaces %s unit %d family %s address %s",
						name, unitNum, familyName, addr)
				}
			}
		}
	}
}

func writeRoutingOptions(b *strings.Builder, ro *RoutingOptions) {
	if ro == nil {
		return
	}
	if ro.RouterID != "" {
		writeLine(b, "set routing-options router-id %s", ro.RouterID)
	}
	if ro.AutonomousSystem != 0 {
		writeLine(b, "set routing-options autonomous-system %d", ro.AutonomousSystem)
	}

	routes := append([]*StaticRoute(nil), ro.StaticRoutes...)
	sort.Slice(routes, func(i, j int) bool {
		if routes[i] == nil || routes[j] == nil {
			return routes[j] != nil
		}
		if routes[i].Prefix != routes[j].Prefix {
			return routes[i].Prefix < routes[j].Prefix
		}
		if routes[i].NextHop != routes[j].NextHop {
			return routes[i].NextHop < routes[j].NextHop
		}
		return routes[i].Distance < routes[j].Distance
	})
	for _, route := range routes {
		if route == nil {
			continue
		}
		base := "set routing-options static route " + route.Prefix
		if route.NextHop != "" {
			writeLine(b, "%s next-hop %s", base, route.NextHop)
		}
		if route.Distance > 0 {
			writeLine(b, "%s preference %d", base, route.Distance)
		}
		if route.BFDMultihop {
			writeLine(b, "%s bfd-liveness-detection multihop", base)
		}
		if route.BFDSource != "" {
			writeLine(b, "%s bfd-liveness-detection local-address %s", base, route.BFDSource)
		}
		if route.BFDProfile != "" {
			writeLine(b, "%s bfd-liveness-detection profile %s", base, EscapeValue(route.BFDProfile))
		}
		if route.BFD && !route.BFDMultihop && route.BFDSource == "" && route.BFDProfile == "" {
			writeLine(b, "%s bfd-liveness-detection", base)
		}
	}
}

func writeRoutingInstances(b *strings.Builder, instances map[string]*RoutingInstance) {
	for _, name := range sortedKeys(instances) {
		instance := instances[name]
		if instance == nil {
			continue
		}
		if instance.InstanceType != "" {
			writeLine(b, "set routing-instances %s instance-type %s", name, instance.InstanceType)
		}
		if instance.RouteDistinguisher != "" {
			writeLine(b, "set routing-instances %s route-distinguisher %s", name, instance.RouteDistinguisher)
		}
		if instance.VRFTarget != "" {
			writeLine(b, "set routing-instances %s vrf-target %s", name, instance.VRFTarget)
		}
		for _, target := range instance.VRFTargetImport {
			writeLine(b, "set routing-instances %s vrf-target import %s", name, target)
		}
		for _, target := range instance.VRFTargetExport {
			writeLine(b, "set routing-instances %s vrf-target export %s", name, target)
		}
		for _, policy := range instance.VRFImport {
			writeLine(b, "set routing-instances %s vrf-import %s", name, EscapeValue(policy))
		}
		for _, policy := range instance.VRFExport {
			writeLine(b, "set routing-instances %s vrf-export %s", name, EscapeValue(policy))
		}
		interfaces := append([]string(nil), instance.Interfaces...)
		sort.Strings(interfaces)
		for _, iface := range interfaces {
			writeLine(b, "set routing-instances %s interface %s", name, iface)
		}
	}
}

func writeProtocols(b *strings.Builder, pc *ProtocolConfig) {
	if pc == nil {
		return
	}
	writeBFD(b, pc.BFD)
	writeBGP(b, pc.BGP)
	writeEVPN(b, pc.EVPN)
	writeOSPF(b, "ospf", pc.OSPF)
	writeOSPF(b, "ospf3", pc.OSPF3)
	writeCore(b, pc)
	writeSegmentRouting(b, pc.SegmentRouting)
	writeMPLS(b, pc.MPLS)
	writeVRRP(b, pc.VRRP)
}

func writeBFD(b *strings.Builder, bfd *BFDConfig) {
	if bfd == nil {
		return
	}
	for _, name := range sortedKeys(bfd.Profiles) {
		profile := bfd.Profiles[name]
		if profile == nil {
			continue
		}
		if profile.ReceiveInterval != 0 {
			writeLine(b, "set protocols bfd profile %s receive-interval %d", EscapeValue(name), profile.ReceiveInterval)
		}
		if profile.TransmitInterval != 0 {
			writeLine(b, "set protocols bfd profile %s transmit-interval %d", EscapeValue(name), profile.TransmitInterval)
		}
		if profile.DetectMultiplier != 0 {
			writeLine(b, "set protocols bfd profile %s detect-multiplier %d", EscapeValue(name), profile.DetectMultiplier)
		}
		if profile.EchoMode {
			writeLine(b, "set protocols bfd profile %s echo-mode", EscapeValue(name))
		}
		if profile.PassiveMode {
			writeLine(b, "set protocols bfd profile %s passive-mode", EscapeValue(name))
		}
	}
	for _, address := range sortedKeys(bfd.Peers) {
		peer := bfd.Peers[address]
		if peer == nil {
			continue
		}
		base := fmt.Sprintf("set protocols bfd peer %s", EscapeValue(address))
		if peer.LocalAddress != "" {
			writeLine(b, "%s local-address %s", base, EscapeValue(peer.LocalAddress))
		}
		if peer.Interface != "" {
			writeLine(b, "%s interface %s", base, peer.Interface)
		}
		if peer.VRF != "" {
			writeLine(b, "%s vrf %s", base, EscapeValue(peer.VRF))
		}
		if peer.Multihop {
			writeLine(b, "%s multihop", base)
		}
		if peer.Profile != "" {
			writeLine(b, "%s profile %s", base, EscapeValue(peer.Profile))
		}
		if peer.ReceiveInterval != 0 {
			writeLine(b, "%s receive-interval %d", base, peer.ReceiveInterval)
		}
		if peer.TransmitInterval != 0 {
			writeLine(b, "%s transmit-interval %d", base, peer.TransmitInterval)
		}
		if peer.DetectMultiplier != 0 {
			writeLine(b, "%s detect-multiplier %d", base, peer.DetectMultiplier)
		}
		if peer.EchoMode {
			writeLine(b, "%s echo-mode", base)
		}
		if peer.PassiveMode {
			writeLine(b, "%s passive-mode", base)
		}
		if peer.Shutdown {
			writeLine(b, "%s shutdown", base)
		}
	}
}

func writeEVPN(b *strings.Builder, evpn *EVPNConfig) {
	if evpn == nil {
		return
	}
	for _, vni := range sortedInts(evpn.VNIs) {
		entry := evpn.VNIs[vni]
		if entry == nil {
			continue
		}
		base := fmt.Sprintf("set protocols evpn vni %d", vni)
		if entry.Type != "" {
			writeLine(b, "%s type %s", base, entry.Type)
		}
		if entry.BridgeDomain != "" {
			writeLine(b, "%s bridge-domain %s", base, EscapeValue(entry.BridgeDomain))
		}
		if entry.VLANID != 0 {
			writeLine(b, "%s vlan-id %d", base, entry.VLANID)
		}
		if entry.InnerVLANID != 0 {
			writeLine(b, "%s inner-vlan-id %d", base, entry.InnerVLANID)
		}
		if entry.RoutingInstance != "" {
			writeLine(b, "%s routing-instance %s", base, EscapeValue(entry.RoutingInstance))
		}
		if entry.RouteDistinguisher != "" {
			writeLine(b, "%s route-distinguisher %s", base, entry.RouteDistinguisher)
		}
		if entry.VRFTarget != "" {
			writeLine(b, "%s vrf-target %s", base, entry.VRFTarget)
		}
		for _, target := range sortedStrings(entry.VRFTargetImport) {
			writeLine(b, "%s vrf-target import %s", base, target)
		}
		for _, target := range sortedStrings(entry.VRFTargetExport) {
			writeLine(b, "%s vrf-target export %s", base, target)
		}
		if entry.SourceInterface != "" {
			writeLine(b, "%s source-interface %s", base, entry.SourceInterface)
		}
		if entry.SourceAddress != "" {
			writeLine(b, "%s source-address %s", base, entry.SourceAddress)
		}
		if entry.MulticastGroup != "" {
			writeLine(b, "%s multicast-group %s", base, entry.MulticastGroup)
		}
		if entry.RemoteVTEP != "" {
			writeLine(b, "%s remote-vtep %s", base, entry.RemoteVTEP)
		}
		if entry.AccessInterface != "" {
			writeLine(b, "%s access-interface %s", base, entry.AccessInterface)
		}
		if entry.ESI != "" {
			writeLine(b, "%s esi %s", base, entry.ESI)
			writeLine(b, "%s redundancy-mode %s", base, entry.RedundancyMode)
			writeLine(b, "%s df-preference %d", base, entry.DFPreference)
		}
		if entry.GatewayAddress != "" {
			writeLine(b, "%s gateway-address %s", base, entry.GatewayAddress)
		}
		if entry.GatewayAddressV6 != "" {
			writeLine(b, "%s gateway-address-v6 %s", base, entry.GatewayAddressV6)
		}
	}
}

func sortedStrings(values []string) []string {
	sorted := append([]string(nil), values...)
	sort.Strings(sorted)
	return sorted
}

func writeMPLS(b *strings.Builder, mpls *MPLSConfig) {
	if mpls == nil {
		return
	}
	interfaces := append([]string(nil), mpls.Interfaces...)
	sort.Strings(interfaces)
	for _, iface := range interfaces {
		writeLine(b, "set protocols mpls interface %s", iface)
	}
}

func writeVRRP(b *strings.Builder, vrrp *VRRPConfig) {
	if vrrp == nil {
		return
	}
	for _, groupName := range sortedKeys(vrrp.Groups) {
		group := vrrp.Groups[groupName]
		if group == nil {
			continue
		}
		if group.Interface != "" {
			writeLine(b, "set protocols vrrp group %s interface %s", groupName, group.Interface)
		}
		if group.VirtualAddress != "" {
			writeLine(b, "set protocols vrrp group %s virtual-address %s", groupName, group.VirtualAddress)
		}
		if group.Priority != 0 {
			writeLine(b, "set protocols vrrp group %s priority %d", groupName, group.Priority)
		}
		if group.AdvertisementIntervalMS != 0 {
			writeLine(b, "set protocols vrrp group %s advertisement-interval-ms %d", groupName, group.AdvertisementIntervalMS)
		}
		if group.Preempt {
			writeLine(b, "set protocols vrrp group %s preempt", groupName)
		}
	}
}

func writeBGP(b *strings.Builder, bgp *BGPConfig) {
	if bgp == nil {
		return
	}
	if bgp.FlowPeer != "" {
		writeLine(b, "set protocols bgp flowspec neighbor %s input-interface %s", bgp.FlowPeer, bgp.FlowInput)
	}
	if bgp.RPKICache != "" {
		writeLine(b, "set protocols bgp rpki-cache %s", bgp.RPKICache)
	}
	for _, groupName := range sortedKeys(bgp.Groups) {
		group := bgp.Groups[groupName]
		if group == nil {
			continue
		}
		if group.Type != "" {
			writeLine(b, "set protocols bgp group %s type %s", groupName, group.Type)
		}
		if group.VPNv4 {
			writeLine(b, "set protocols bgp group %s family inet-vpn unicast", groupName)
		}
		if group.VPNv6 {
			writeLine(b, "set protocols bgp group %s family inet6-vpn unicast", groupName)
		}
		if group.Import != "" {
			writeLine(b, "set protocols bgp group %s import %s", groupName, group.Import)
		}
		if group.Export != "" {
			writeLine(b, "set protocols bgp group %s export %s", groupName, group.Export)
		}
		for _, neighborIP := range sortedKeys(group.Neighbors) {
			neighbor := group.Neighbors[neighborIP]
			if neighbor == nil {
				continue
			}
			if neighbor.PeerAS != 0 {
				writeLine(b, "set protocols bgp group %s neighbor %s peer-as %d",
					groupName, neighborIP, neighbor.PeerAS)
			}
			if neighbor.Description != "" {
				writeLine(b, "set protocols bgp group %s neighbor %s description %s",
					groupName, neighborIP, EscapeValue(neighbor.Description))
			}
			if neighbor.LocalAddress != "" {
				writeLine(b, "set protocols bgp group %s neighbor %s local-address %s",
					groupName, neighborIP, neighbor.LocalAddress)
			}
			if neighbor.BFDProfile != "" {
				writeLine(b, "set protocols bgp group %s neighbor %s bfd-liveness-detection profile %s",
					groupName, neighborIP, EscapeValue(neighbor.BFDProfile))
			} else if neighbor.BFD {
				writeLine(b, "set protocols bgp group %s neighbor %s bfd-liveness-detection",
					groupName, neighborIP)
			}
		}
	}
}

func writeOSPF(b *strings.Builder, protocol string, ospf *OSPFConfig) {
	if ospf == nil {
		return
	}
	if ospf.RouterID != "" {
		writeLine(b, "set protocols %s router-id %s", protocol, ospf.RouterID)
	}
	for _, areaName := range sortedKeys(ospf.Areas) {
		area := ospf.Areas[areaName]
		if area == nil {
			continue
		}
		for _, ifaceName := range sortedKeys(area.Interfaces) {
			ospfIface := area.Interfaces[ifaceName]
			if ospfIface == nil {
				continue
			}
			base := fmt.Sprintf("set protocols %s area %s interface %s", protocol, areaName, ifaceName)
			wrote := false
			if ospfIface.Passive {
				writeLine(b, "%s passive", base)
				wrote = true
			}
			if ospfIface.Metric > 0 {
				writeLine(b, "%s metric %d", base, ospfIface.Metric)
				wrote = true
			}
			if ospfIface.PrioritySet || ospfIface.Priority > 0 {
				writeLine(b, "%s priority %d", base, ospfIface.Priority)
				wrote = true
			}
			if ospfIface.BFDProfile != "" {
				writeLine(b, "%s bfd-liveness-detection profile %s", base, EscapeValue(ospfIface.BFDProfile))
				wrote = true
			} else if ospfIface.BFD {
				writeLine(b, "%s bfd-liveness-detection", base)
				wrote = true
			}
			if !wrote {
				writeLine(b, "%s", base)
			}
		}
	}
}

func writePolicyOptions(b *strings.Builder, po *PolicyOptions) {
	if po == nil {
		return
	}
	for _, listName := range sortedKeys(po.PrefixLists) {
		list := po.PrefixLists[listName]
		if list == nil {
			continue
		}
		prefixes := append([]string(nil), list.Prefixes...)
		sort.Strings(prefixes)
		for _, prefix := range prefixes {
			writeLine(b, "set policy-options prefix-list %s %s", listName, prefix)
		}
	}
	for _, policyName := range sortedKeys(po.PolicyStatements) {
		policy := po.PolicyStatements[policyName]
		if policy == nil {
			continue
		}
		for _, term := range policy.Terms {
			if term == nil || term.Name == "" {
				continue
			}
			writePolicyTerm(b, policyName, term)
		}
	}
}

func writePolicyTerm(b *strings.Builder, policyName string, term *PolicyTerm) {
	base := fmt.Sprintf("set policy-options policy-statement %s term %s", policyName, term.Name)
	if term.From != nil {
		prefixLists := append([]string(nil), term.From.PrefixLists...)
		sort.Strings(prefixLists)
		for _, listName := range prefixLists {
			writeLine(b, "%s from prefix-list %s", base, listName)
		}
		if term.From.Protocol != "" {
			writeLine(b, "%s from protocol %s", base, term.From.Protocol)
		}
		if term.From.Neighbor != "" {
			writeLine(b, "%s from neighbor %s", base, term.From.Neighbor)
		}
		if term.From.ValidationState != "" {
			writeLine(b, "%s from validation-state %s", base, term.From.ValidationState)
		}
		if term.From.ASPath != "" {
			writeLine(b, "%s from as-path %s", base, EscapeValue(term.From.ASPath))
		}
	}
	if term.Then != nil {
		if term.Then.Accept != nil {
			if *term.Then.Accept {
				writeLine(b, "%s then accept", base)
			} else {
				writeLine(b, "%s then reject", base)
			}
		}
		if term.Then.LocalPreference != nil {
			writeLine(b, "%s then local-preference %d", base, *term.Then.LocalPreference)
		}
		if term.Then.Community != "" {
			writeLine(b, "%s then community %s", base, EscapeValue(term.Then.Community))
		}
	}
}

func writeClassOfService(b *strings.Builder, cos *ClassOfServiceConfig) {
	if cos == nil {
		return
	}
	for _, name := range sortedKeys(cos.ForwardingClasses) {
		fc := cos.ForwardingClasses[name]
		if fc == nil {
			continue
		}
		writeLine(b, "set class-of-service forwarding-classes class %s queue-num %d", name, fc.Queue)
	}
	for _, name := range sortedKeys(cos.TrafficControlProfiles) {
		profile := cos.TrafficControlProfiles[name]
		if profile == nil {
			continue
		}
		if profile.PolicingRate != 0 {
			writeLine(b, "set class-of-service traffic-control-profiles %s policing-rate %d", name, profile.PolicingRate)
		}
		if profile.BurstSize != 0 {
			writeLine(b, "set class-of-service traffic-control-profiles %s burst-size %d", name, profile.BurstSize)
		}
		if profile.MarkDSCP != "" {
			writeLine(b, "set class-of-service traffic-control-profiles %s mark-dscp %s", name, profile.MarkDSCP)
		}
		if profile.ShapingRate != 0 {
			writeLine(b, "set class-of-service traffic-control-profiles %s shaping-rate %d", name, profile.ShapingRate)
		}
		if profile.SchedulerMap != "" {
			writeLine(b, "set class-of-service traffic-control-profiles %s scheduler-map %s", name, profile.SchedulerMap)
		}
		if profile.PriorityDSCP != "" {
			writeLine(b, "set class-of-service traffic-control-profiles %s priority-dscp %s", name, profile.PriorityDSCP)
		}
		if profile.PriorityRate != 0 {
			writeLine(b, "set class-of-service traffic-control-profiles %s priority-rate %d", name, profile.PriorityRate)
		}
		if profile.DefaultRate != 0 {
			writeLine(b, "set class-of-service traffic-control-profiles %s default-rate %d", name, profile.DefaultRate)
		}
	}
	for _, name := range sortedKeys(cos.Interfaces) {
		iface := cos.Interfaces[name]
		if iface == nil || iface.OutputTrafficControlProfile == "" {
			continue
		}
		writeLine(b, "set class-of-service interfaces %s output-traffic-control-profile %s",
			name, iface.OutputTrafficControlProfile)
	}
}

func writeSecurity(b *strings.Builder, sec *SecurityConfig) {
	if sec == nil || sec.RateLimit == nil {
		return
	}
	if sec.RateLimit.PerIP != 0 {
		writeLine(b, "set security rate-limit per-ip %d", sec.RateLimit.PerIP)
	}
	if sec.RateLimit.PerUser != 0 {
		writeLine(b, "set security rate-limit per-user %d", sec.RateLimit.PerUser)
	}
}
