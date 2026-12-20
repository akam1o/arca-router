package netconf

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/akam1o/arca-router/pkg/config"
)

// XML Namespace constants per Phase 2 plan
const (
	NetconfBaseNS    = "urn:ietf:params:xml:ns:netconf:base:1.0"
	IETFInterfacesNS = "urn:ietf:params:xml:ns:yang:ietf-interfaces"
	IETFRoutingNS    = "urn:ietf:params:xml:ns:yang:ietf-routing"
	IETFSystemNS     = "urn:ietf:params:xml:ns:yang:ietf-system"
	ArcaConfigNS     = "urn:arca:router:config:1.0"
	ArcaStateNS      = "urn:arca:router:state:1.0"
)

// XML size and depth limits per Phase 2 plan Section 10.1
const (
	MaxXMLDepth      = 50
	MaxXMLElements   = 10000
	MaxXMLAttributes = 20
	MaxXMLSize       = 10 * 1024 * 1024 // 10MB
)

// ConfigToXML converts internal config to NETCONF <data> content with optional filtering
// This implements Phase 2 Step 3: XML↔Config Conversion
func ConfigToXML(cfg *config.Config, filter *Filter) ([]byte, error) {
	if cfg == nil {
		return []byte{}, nil
	}

	var buf bytes.Buffer

	// System configuration
	if cfg.System != nil && (filter == nil || filterMatches(filter, "system")) {
		if err := writeSystemXML(&buf, cfg.System); err != nil {
			return nil, fmt.Errorf("failed to serialize system config: %w", err)
		}
	}

	// Chassis clustering configuration
	if cfg.Chassis != nil && (filter == nil || filterMatches(filter, "chassis")) {
		if err := writeChassisXML(&buf, cfg.Chassis); err != nil {
			return nil, fmt.Errorf("failed to serialize chassis config: %w", err)
		}
	}

	// Interfaces configuration - use IETF interfaces namespace
	if len(cfg.Interfaces) > 0 && (filter == nil || filterMatches(filter, "interfaces")) {
		if err := writeInterfacesXML(&buf, cfg.Interfaces, filter); err != nil {
			return nil, fmt.Errorf("failed to serialize interfaces: %w", err)
		}
	}

	if (cfg.IPFIX != nil || cfg.NAT44 != nil || cfg.NAT64 != nil) && (filter == nil || filterMatches(filter, "forwarding-options")) {
		var value *xmlIPFIX
		if cfg.IPFIX != nil {
			value = &xmlIPFIX{IPFIX: cfg.IPFIX}
			for _, name := range sortedStringKeys(cfg.IPFIX.Interfaces) {
				mode := cfg.IPFIX.Interfaces[name]
				if mode == "inet" {
					value.IPv4 = append(value.IPv4, name)
				} else {
					value.Observations = append(value.Observations, xmlObservation{Name: name, Family: mode})
				}
			}
		}
		data, err := xml.Marshal(struct {
			IPFIX   *xmlIPFIX     `xml:"ipfix,omitempty"`
			NAT44   *config.NAT44 `xml:"nat44,omitempty"`
			NAT64   *config.NAT64 `xml:"nat64,omitempty"`
			XMLName xml.Name      `xml:"forwarding-options"`
			NS      string        `xml:"xmlns,attr"`
		}{IPFIX: value, NAT44: cfg.NAT44, NAT64: cfg.NAT64, NS: ArcaConfigNS})
		if err != nil {
			return nil, err
		}
		buf.Write(data)
		buf.WriteByte('\n')
	}
	if len(cfg.Firewall) > 0 && (filter == nil || filterMatches(filter, "firewall")) {
		buf.WriteString(`  <firewall xmlns="` + ArcaConfigNS + `">` + "\n")
		for _, key := range sortedStringKeys(cfg.Firewall) {
			family, name, _ := strings.Cut(key, "/")
			data, err := xml.Marshal(xmlFilter{Family: family, Name: name, Terms: cfg.Firewall[key]})
			if err != nil {
				return nil, err
			}
			buf.Write(data)
		}
		buf.WriteString("</firewall>\n")
	}
	// Routing options - use IETF routing namespace
	// Note: XML element is "routing" but internal name is "routing-options"
	if cfg.RoutingOptions != nil && (filter == nil || filterMatches(filter, "routing") || filterMatches(filter, "routing-options")) {
		if err := writeRoutingOptionsXML(&buf, cfg.RoutingOptions, filter); err != nil {
			return nil, fmt.Errorf("failed to serialize routing options: %w", err)
		}
	}

	// Routing instances
	if len(cfg.RoutingInstances) > 0 && (filter == nil || filterMatches(filter, "routing-instances")) {
		if err := writeRoutingInstancesXML(&buf, cfg.RoutingInstances); err != nil {
			return nil, fmt.Errorf("failed to serialize routing instances: %w", err)
		}
	}

	// Protocols (BGP, OSPF)
	if cfg.Protocols != nil && (filter == nil || filterMatches(filter, "protocols")) {
		if err := writeProtocolsXML(&buf, cfg.Protocols); err != nil {
			return nil, fmt.Errorf("failed to serialize protocols: %w", err)
		}
	}

	// Class of service
	if cfg.ClassOfService != nil && (filter == nil || filterMatches(filter, "class-of-service")) {
		if err := writeClassOfServiceXML(&buf, cfg.ClassOfService); err != nil {
			return nil, fmt.Errorf("failed to serialize class of service: %w", err)
		}
	}

	// Security configuration; user secrets are intentionally omitted.
	if cfg.Security != nil && (filter == nil || filterMatches(filter, "security")) {
		if err := writeSecurityXML(&buf, cfg.Security); err != nil {
			return nil, fmt.Errorf("failed to serialize security config: %w", err)
		}
	}

	result := buf.Bytes()

	// Validate size
	if len(result) > MaxXMLSize {
		return nil, NewRPCError(ErrorTypeProtocol, ErrorTagInvalidValue,
			fmt.Sprintf("generated XML exceeds size limit (%d bytes)", MaxXMLSize)).
			WithPath("/rpc/get-config").
			WithAppTag("size-limit")
	}

	return result, nil
}

// writeSystemXML writes system configuration to XML
func writeSystemXML(buf *bytes.Buffer, sys *config.SystemConfig) error {
	buf.WriteString(`  <system xmlns="` + ArcaConfigNS + `">`)
	buf.WriteString("\n")

	if sys.HostName != "" {
		buf.WriteString(`    <host-name>`)
		if err := xml.EscapeText(buf, []byte(sys.HostName)); err != nil {
			return err
		}
		buf.WriteString(`</host-name>`)
		buf.WriteString("\n")
	}

	if db := sys.ConfigurationDatabase; db != nil {
		if err := db.Validate(); err != nil {
			return err
		}
		fmt.Fprintf(buf, "    <configuration-database><max-configurations>%d</max-configurations></configuration-database>\n", db.MaxConfigurations)
	}
	if sys.Services != nil {
		buf.WriteString(`    <services>`)
		buf.WriteString("\n")
		if err := writeSystemServicesXML(buf, sys.Services); err != nil {
			return err
		}
		buf.WriteString(`    </services>`)
		buf.WriteString("\n")
	}

	buf.WriteString(`  </system>`)
	buf.WriteString("\n")
	return nil
}

func writeSystemServicesXML(buf *bytes.Buffer, services *config.SystemServicesConfig) error {
	if services.WebUI != nil {
		if err := writeServiceXML(buf, "web-ui", services.WebUI.Enabled, services.WebUI.ListenAddress, services.WebUI.Port, ""); err != nil {
			return err
		}
	}
	if services.Prometheus != nil {
		if err := writeServiceXML(buf, "prometheus", services.Prometheus.Enabled, services.Prometheus.ListenAddress, services.Prometheus.Port, ""); err != nil {
			return err
		}
	}
	if services.SNMP != nil {
		if err := writeServiceXML(buf, "snmp", services.SNMP.Enabled, services.SNMP.ListenAddress, services.SNMP.Port, services.SNMP.Community); err != nil {
			return err
		}
	}
	return nil
}

func writeServiceXML(buf *bytes.Buffer, name string, enabled bool, listenAddress string, port int, community string) error {
	if !enabled && listenAddress == "" && port == 0 && community == "" {
		return nil
	}
	fmt.Fprintf(buf, "      <%s>\n", name)
	if enabled {
		fmt.Fprintf(buf, "        <enabled>%t</enabled>\n", enabled)
	}
	if listenAddress != "" {
		buf.WriteString(`        <listen-address>`)
		if err := xml.EscapeText(buf, []byte(listenAddress)); err != nil {
			return err
		}
		buf.WriteString(`</listen-address>`)
		buf.WriteString("\n")
	}
	if port != 0 {
		fmt.Fprintf(buf, "        <port>%d</port>\n", port)
	}
	if community != "" {
		buf.WriteString(`        <community>`)
		if err := xml.EscapeText(buf, []byte(community)); err != nil {
			return err
		}
		buf.WriteString(`</community>`)
		buf.WriteString("\n")
	}
	fmt.Fprintf(buf, "      </%s>\n", name)
	return nil
}

func writeChassisXML(buf *bytes.Buffer, chassis *config.ChassisConfig) error {
	if chassis.Cluster == nil {
		return nil
	}
	cluster := chassis.Cluster

	buf.WriteString(`  <chassis xmlns="` + ArcaConfigNS + `">`)
	buf.WriteString("\n")
	buf.WriteString(`    <cluster>`)
	buf.WriteString("\n")
	if cluster.Enabled {
		buf.WriteString(`      <enabled>true</enabled>`)
		buf.WriteString("\n")
	}
	for _, name := range sortedStringKeys(cluster.Nodes) {
		node := cluster.Nodes[name]
		if node == nil {
			continue
		}
		buf.WriteString(`      <node>`)
		buf.WriteString("\n")
		buf.WriteString(`        <name>`)
		if err := xml.EscapeText(buf, []byte(name)); err != nil {
			return err
		}
		buf.WriteString(`</name>`)
		buf.WriteString("\n")
		if node.Address != "" {
			buf.WriteString(`        <address>`)
			if err := xml.EscapeText(buf, []byte(node.Address)); err != nil {
				return err
			}
			buf.WriteString(`</address>`)
			buf.WriteString("\n")
		}
		if node.Priority != 0 {
			fmt.Fprintf(buf, "        <priority>%d</priority>\n", node.Priority)
		}
		buf.WriteString(`      </node>`)
		buf.WriteString("\n")
	}
	if cluster.Sync != nil && cluster.Sync.Etcd != nil && len(cluster.Sync.Etcd.Endpoints) > 0 {
		buf.WriteString(`      <sync>`)
		buf.WriteString("\n")
		buf.WriteString(`        <etcd>`)
		buf.WriteString("\n")
		for _, endpoint := range cluster.Sync.Etcd.Endpoints {
			buf.WriteString(`          <endpoint>`)
			if err := xml.EscapeText(buf, []byte(endpoint)); err != nil {
				return err
			}
			buf.WriteString(`</endpoint>`)
			buf.WriteString("\n")
		}
		buf.WriteString(`        </etcd>`)
		buf.WriteString("\n")
		buf.WriteString(`      </sync>`)
		buf.WriteString("\n")
	}
	buf.WriteString(`    </cluster>`)
	buf.WriteString("\n")
	buf.WriteString(`  </chassis>`)
	buf.WriteString("\n")
	return nil
}

func escapeXML(value string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(value))
	return b.String()
}

// writeInterfacesXML writes interfaces configuration to XML with IETF namespace.
func writeInterfacesXML(buf *bytes.Buffer, interfaces map[string]*config.Interface, filter *Filter) error {
	xpathFilter := outputXPathFilter(filter)
	buf.WriteString(`  <interfaces xmlns="` + IETFInterfacesNS + `">`)
	buf.WriteString("\n")

	for _, name := range sortedStringKeys(interfaces) {
		iface := interfaces[name]
		if !interfaceMatchesXPathPredicates(xpathFilter, name, iface) {
			continue
		}

		buf.WriteString(`    <interface>`)
		buf.WriteString("\n")

		buf.WriteString(`      <name>`)
		if err := xml.EscapeText(buf, []byte(name)); err != nil {
			return err
		}
		buf.WriteString(`</name>`)
		buf.WriteString("\n")

		if iface.Description != "" {
			buf.WriteString(`      <description>`)
			if err := xml.EscapeText(buf, []byte(iface.Description)); err != nil {
				return err
			}
			buf.WriteString(`</description>`)
			buf.WriteString("\n")
		}

		if iface.Aggregate != "" {
			fmt.Fprintf(buf, "      <aggregate>%s</aggregate>\n", escapeXML(iface.Aggregate))
		}
		if iface.LACP {
			fmt.Fprintf(buf, "      <lacp>%s</lacp>\n", iface.LACPMode())
		}
		// Units (sub-interfaces)
		if len(iface.Units) > 0 {
			for _, unitNum := range sortedIntKeys(iface.Units) {
				unit := iface.Units[unitNum]
				buf.WriteString(`      <unit>`)
				buf.WriteString("\n")

				fmt.Fprintf(buf, "        <name>%d</name>\n", unitNum)
				if unit.VLANID != 0 {
					fmt.Fprintf(buf, "        <vlan-id>%d</vlan-id>\n", unit.VLANID)
				}

				// Address families
				if len(unit.Family) > 0 {
					for _, familyName := range sortedStringKeys(unit.Family) {
						family := unit.Family[familyName]
						buf.WriteString(`        <family>`)
						buf.WriteString("\n")

						buf.WriteString(`          <name>`)
						if err := xml.EscapeText(buf, []byte(familyName)); err != nil {
							return err
						}
						buf.WriteString(`</name>`)
						buf.WriteString("\n")

						if family.Input != "" {
							fmt.Fprintf(buf, "          <input>%s</input>\n", escapeXML(family.Input))
						}
						if family.Output != "" {
							fmt.Fprintf(buf, "          <output>%s</output>\n", escapeXML(family.Output))
						}
						// Addresses
						if len(family.Addresses) > 0 {
							for _, addr := range family.Addresses {
								buf.WriteString(`          <address>`)
								if err := xml.EscapeText(buf, []byte(addr)); err != nil {
									return err
								}
								buf.WriteString(`</address>`)
								buf.WriteString("\n")
							}
						}

						buf.WriteString(`        </family>`)
						buf.WriteString("\n")
					}
				}

				buf.WriteString(`      </unit>`)
				buf.WriteString("\n")
			}
		}

		buf.WriteString(`    </interface>`)
		buf.WriteString("\n")
	}

	buf.WriteString(`  </interfaces>`)
	buf.WriteString("\n")
	return nil
}

// writeRoutingOptionsXML writes routing options to XML with IETF routing namespace.
func writeRoutingOptionsXML(buf *bytes.Buffer, ro *config.RoutingOptions, filter *Filter) error {
	xpathFilter := outputXPathFilter(filter)
	buf.WriteString(`  <routing xmlns="` + IETFRoutingNS + `">`)
	buf.WriteString("\n")

	if ro.RouterID != "" {
		buf.WriteString(`    <router-id>`)
		if err := xml.EscapeText(buf, []byte(ro.RouterID)); err != nil {
			return err
		}
		buf.WriteString(`</router-id>`)
		buf.WriteString("\n")
	}

	if ro.AutonomousSystem != 0 {
		fmt.Fprintf(buf, "    <autonomous-system>%d</autonomous-system>\n", ro.AutonomousSystem)
	}

	// Static routes
	if len(ro.StaticRoutes) > 0 {
		buf.WriteString(`    <static-routes>`)
		buf.WriteString("\n")

		for _, route := range ro.StaticRoutes {
			if !staticRouteMatchesXPathPredicates(xpathFilter, route) {
				continue
			}

			buf.WriteString(`      <route>`)
			buf.WriteString("\n")

			buf.WriteString(`        <prefix>`)
			if err := xml.EscapeText(buf, []byte(route.Prefix)); err != nil {
				return err
			}
			buf.WriteString(`</prefix>`)
			buf.WriteString("\n")

			buf.WriteString(`        <next-hop>`)
			if err := xml.EscapeText(buf, []byte(route.NextHop)); err != nil {
				return err
			}
			buf.WriteString(`</next-hop>`)
			buf.WriteString("\n")

			if route.Distance > 0 {
				fmt.Fprintf(buf, "        <distance>%d</distance>\n", route.Distance)
			}

			if route.BFD || route.BFDProfile != "" || route.BFDSource != "" || route.BFDMultihop {
				buf.WriteString(`        <bfd>true</bfd>`)
				buf.WriteString("\n")
			}

			if route.BFDProfile != "" {
				buf.WriteString(`        <bfd-profile>`)
				if err := xml.EscapeText(buf, []byte(route.BFDProfile)); err != nil {
					return err
				}
				buf.WriteString(`</bfd-profile>`)
				buf.WriteString("\n")
			}

			if route.BFDSource != "" {
				buf.WriteString(`        <bfd-source>`)
				if err := xml.EscapeText(buf, []byte(route.BFDSource)); err != nil {
					return err
				}
				buf.WriteString(`</bfd-source>`)
				buf.WriteString("\n")
			}

			if route.BFDMultihop {
				buf.WriteString(`        <bfd-multihop>true</bfd-multihop>`)
				buf.WriteString("\n")
			}

			buf.WriteString(`      </route>`)
			buf.WriteString("\n")
		}

		buf.WriteString(`    </static-routes>`)
		buf.WriteString("\n")
	}

	buf.WriteString(`  </routing>`)
	buf.WriteString("\n")
	return nil
}

func outputXPathFilter(filter *Filter) *XPathFilter {
	xpathFilter, err := parseFilterXPathWithNamespaces(filter)
	if err != nil {
		return nil
	}
	return xpathFilter
}

func interfaceMatchesXPathPredicates(xpathFilter *XPathFilter, name string, iface *config.Interface) bool {
	return interfacePredicatesMatch(xpathFilter, name, iface, nil, false)
}

func interfaceStateMatchesXPathPredicates(xpathFilter *XPathFilter, name string, iface *config.Interface, state *InterfaceOperationalState) bool {
	return interfacePredicatesMatch(xpathFilter, name, iface, state, true)
}

func interfacePredicatesMatch(xpathFilter *XPathFilter, name string, iface *config.Interface, state *InterfaceOperationalState, includeState bool) bool {
	segmentIndex, ok := xpathListSegmentIndex(xpathFilter, []string{"interfaces", "interface"})
	if !ok {
		return true
	}
	for key, want := range xpathFilter.Predicates[segmentIndex] {
		var got string
		switch key {
		case "name":
			got = name
		case "description":
			if iface != nil {
				got = iface.Description
			}
		case "admin-status":
			if !includeState {
				return false
			}
			got = interfaceAdminStatus(state)
		case "oper-status":
			if !includeState {
				return false
			}
			got = interfaceOperStatus(state)
		case "phys-address":
			if !includeState {
				return false
			}
			if state != nil {
				got = state.MAC
			}
		case "qos-profile":
			if !includeState {
				return false
			}
			if state != nil {
				got = state.QoSProfile
			}
		case "ipv4-table-id":
			if !includeState {
				return false
			}
			if state != nil {
				got = strconv.FormatUint(uint64(state.IPv4TableID), 10)
			}
		case "ipv6-table-id":
			if !includeState {
				return false
			}
			if state != nil {
				got = strconv.FormatUint(uint64(state.IPv6TableID), 10)
			}
		default:
			return false
		}
		if got != want {
			return false
		}
	}
	return true
}

func staticRouteMatchesXPathPredicates(xpathFilter *XPathFilter, route *config.StaticRoute) bool {
	segmentIndex, ok := xpathStaticRouteSegmentIndex(xpathFilter)
	if !ok {
		return true
	}
	if route == nil {
		return false
	}
	for key, want := range xpathFilter.Predicates[segmentIndex] {
		var got string
		switch key {
		case "prefix":
			got = route.Prefix
		case "next-hop":
			got = route.NextHop
		case "distance":
			if route.Distance == 0 {
				return false
			}
			got = strconv.Itoa(route.Distance)
		case "bfd":
			if !route.BFD && route.BFDProfile == "" && route.BFDSource == "" && !route.BFDMultihop {
				return false
			}
			got = "true"
		case "bfd-profile":
			got = route.BFDProfile
		case "bfd-source":
			got = route.BFDSource
		case "bfd-multihop":
			if !route.BFDMultihop {
				return false
			}
			got = "true"
		default:
			return false
		}
		if got != want {
			return false
		}
	}
	return true
}

func xpathStaticRouteSegmentIndex(xpathFilter *XPathFilter) (int, bool) {
	if index, ok := xpathListSegmentIndex(xpathFilter, []string{"routing", "static-routes", "route"}); ok {
		return index, true
	}
	return xpathListSegmentIndex(xpathFilter, []string{"routing-options", "static", "route"})
}

func xpathListSegmentIndex(xpathFilter *XPathFilter, path []string) (int, bool) {
	if xpathFilter == nil || len(xpathFilter.Segments) < len(path) {
		return 0, false
	}
	for i, segment := range path {
		if xpathFilter.Segments[i] != segment {
			return 0, false
		}
	}
	index := len(path) - 1
	if len(xpathFilter.Predicates[index]) == 0 {
		return 0, false
	}
	return index, true
}

func writeRoutingInstancesXML(buf *bytes.Buffer, instances map[string]*config.RoutingInstance) error {
	buf.WriteString(`  <routing-instances xmlns="` + ArcaConfigNS + `">`)
	buf.WriteString("\n")

	for _, name := range sortedStringKeys(instances) {
		instance := instances[name]
		if instance == nil {
			continue
		}
		buf.WriteString(`    <instance>`)
		buf.WriteString("\n")
		buf.WriteString(`      <name>`)
		if err := xml.EscapeText(buf, []byte(name)); err != nil {
			return err
		}
		buf.WriteString(`</name>`)
		buf.WriteString("\n")
		if instance.InstanceType != "" {
			buf.WriteString(`      <instance-type>`)
			if err := xml.EscapeText(buf, []byte(instance.InstanceType)); err != nil {
				return err
			}
			buf.WriteString(`</instance-type>`)
			buf.WriteString("\n")
		}
		if instance.RouteDistinguisher != "" {
			buf.WriteString(`      <route-distinguisher>`)
			if err := xml.EscapeText(buf, []byte(instance.RouteDistinguisher)); err != nil {
				return err
			}
			buf.WriteString(`</route-distinguisher>`)
			buf.WriteString("\n")
		}
		if instance.VRFTarget != "" {
			buf.WriteString(`      <vrf-target>`)
			if err := xml.EscapeText(buf, []byte(instance.VRFTarget)); err != nil {
				return err
			}
			buf.WriteString(`</vrf-target>`)
			buf.WriteString("\n")
		}
		if err := writeStringListXML(buf, "vrf-target-import", instance.VRFTargetImport, "      "); err != nil {
			return err
		}
		if err := writeStringListXML(buf, "vrf-target-export", instance.VRFTargetExport, "      "); err != nil {
			return err
		}
		if err := writeStringListXML(buf, "vrf-import", instance.VRFImport, "      "); err != nil {
			return err
		}
		if err := writeStringListXML(buf, "vrf-export", instance.VRFExport, "      "); err != nil {
			return err
		}
		if err := writeStringListXML(buf, "interface", instance.Interfaces, "      "); err != nil {
			return err
		}
		buf.WriteString(`    </instance>`)
		buf.WriteString("\n")
	}

	buf.WriteString(`  </routing-instances>`)
	buf.WriteString("\n")
	return nil
}

func writeStringListXML(buf *bytes.Buffer, element string, values []string, indent string) error {
	for _, value := range values {
		buf.WriteString(indent)
		fmt.Fprintf(buf, "<%s>", element)
		if err := xml.EscapeText(buf, []byte(value)); err != nil {
			return err
		}
		fmt.Fprintf(buf, "</%s>\n", element)
	}
	return nil
}

func sortedStringKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func sortedStrings(values []string) []string {
	sorted := append([]string(nil), values...)
	sort.Strings(sorted)
	return sorted
}

func sortedIntKeys[V any](m map[int]V) []int {
	keys := make([]int, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Ints(keys)
	return keys
}

// writeProtocolsXML writes protocol configuration to XML
func writeProtocolsXML(buf *bytes.Buffer, protocols *config.ProtocolConfig) error {
	buf.WriteString(`  <protocols xmlns="` + ArcaConfigNS + `">`)
	buf.WriteString("\n")

	if protocols.BFD != nil {
		if err := writeBFDXML(buf, protocols.BFD); err != nil {
			return err
		}
	}

	// BGP
	if protocols.BGP != nil {
		if err := writeBGPXML(buf, protocols.BGP); err != nil {
			return err
		}
	}

	if protocols.EVPN != nil {
		if err := writeEVPNXML(buf, protocols.EVPN); err != nil {
			return err
		}
	}

	// OSPF
	if protocols.OSPF != nil {
		if err := writeOSPFXML(buf, "ospf", protocols.OSPF); err != nil {
			return err
		}
	}
	if protocols.OSPF3 != nil {
		if err := writeOSPFXML(buf, "ospf3", protocols.OSPF3); err != nil {
			return err
		}
	}

	if protocols.SegmentRouting != nil {
		if err := xml.NewEncoder(buf).EncodeElement(protocols.SegmentRouting, xml.StartElement{Name: xml.Name{Local: "segment-routing"}}); err != nil {
			return err
		}
		buf.WriteByte('\n')
	}
	if protocols.ISIS != nil {
		if err := xml.NewEncoder(buf).EncodeElement(protocols.ISIS, xml.StartElement{Name: xml.Name{Local: "isis"}}); err != nil {
			return err
		}
		buf.WriteByte('\n')
	}
	if protocols.LDP != nil {
		if err := xml.NewEncoder(buf).EncodeElement(protocols.LDP, xml.StartElement{Name: xml.Name{Local: "ldp"}}); err != nil {
			return err
		}
		buf.WriteByte('\n')
	}
	if protocols.MPLS != nil {
		if err := writeMPLSXML(buf, protocols.MPLS); err != nil {
			return err
		}
	}

	if protocols.VRRP != nil {
		if err := writeVRRPXML(buf, protocols.VRRP); err != nil {
			return err
		}
	}

	buf.WriteString(`  </protocols>`)
	buf.WriteString("\n")
	return nil
}

func writeBFDXML(buf *bytes.Buffer, bfd *config.BFDConfig) error {
	if len(bfd.Profiles) == 0 && len(bfd.Peers) == 0 {
		return nil
	}
	buf.WriteString(`    <bfd>`)
	buf.WriteString("\n")
	for _, name := range sortedStringKeys(bfd.Profiles) {
		profile := bfd.Profiles[name]
		if profile == nil {
			continue
		}
		buf.WriteString(`      <profile>`)
		buf.WriteString("\n")
		buf.WriteString(`        <name>`)
		if err := xml.EscapeText(buf, []byte(name)); err != nil {
			return err
		}
		buf.WriteString(`</name>`)
		buf.WriteString("\n")
		if err := writeBFDSessionXML(buf, profile.DetectMultiplier, profile.ReceiveInterval, profile.TransmitInterval, profile.EchoMode, profile.PassiveMode, "        "); err != nil {
			return err
		}
		buf.WriteString(`      </profile>`)
		buf.WriteString("\n")
	}
	for _, address := range sortedStringKeys(bfd.Peers) {
		peer := bfd.Peers[address]
		if peer == nil {
			continue
		}
		peerAddress := peer.Address
		if peerAddress == "" {
			peerAddress = address
		}
		buf.WriteString(`      <peer>`)
		buf.WriteString("\n")
		buf.WriteString(`        <address>`)
		if err := xml.EscapeText(buf, []byte(peerAddress)); err != nil {
			return err
		}
		buf.WriteString(`</address>`)
		buf.WriteString("\n")
		if peer.LocalAddress != "" {
			buf.WriteString(`        <local-address>`)
			if err := xml.EscapeText(buf, []byte(peer.LocalAddress)); err != nil {
				return err
			}
			buf.WriteString(`</local-address>`)
			buf.WriteString("\n")
		}
		if peer.Interface != "" {
			buf.WriteString(`        <interface>`)
			if err := xml.EscapeText(buf, []byte(peer.Interface)); err != nil {
				return err
			}
			buf.WriteString(`</interface>`)
			buf.WriteString("\n")
		}
		if peer.VRF != "" {
			buf.WriteString(`        <vrf>`)
			if err := xml.EscapeText(buf, []byte(peer.VRF)); err != nil {
				return err
			}
			buf.WriteString(`</vrf>`)
			buf.WriteString("\n")
		}
		if peer.Multihop {
			buf.WriteString(`        <multihop>true</multihop>`)
			buf.WriteString("\n")
		}
		if peer.Profile != "" {
			buf.WriteString(`        <profile>`)
			if err := xml.EscapeText(buf, []byte(peer.Profile)); err != nil {
				return err
			}
			buf.WriteString(`</profile>`)
			buf.WriteString("\n")
		}
		if err := writeBFDSessionXML(buf, peer.DetectMultiplier, peer.ReceiveInterval, peer.TransmitInterval, peer.EchoMode, peer.PassiveMode, "        "); err != nil {
			return err
		}
		if peer.Shutdown {
			buf.WriteString(`        <shutdown>true</shutdown>`)
			buf.WriteString("\n")
		}
		buf.WriteString(`      </peer>`)
		buf.WriteString("\n")
	}
	buf.WriteString(`    </bfd>`)
	buf.WriteString("\n")
	return nil
}

func writeBFDSessionXML(buf *bytes.Buffer, detectMultiplier, receiveInterval, transmitInterval int, echoMode, passiveMode bool, indent string) error {
	if detectMultiplier != 0 {
		fmt.Fprintf(buf, "%s<detect-multiplier>%d</detect-multiplier>\n", indent, detectMultiplier)
	}
	if receiveInterval != 0 {
		fmt.Fprintf(buf, "%s<receive-interval>%d</receive-interval>\n", indent, receiveInterval)
	}
	if transmitInterval != 0 {
		fmt.Fprintf(buf, "%s<transmit-interval>%d</transmit-interval>\n", indent, transmitInterval)
	}
	if echoMode {
		fmt.Fprintf(buf, "%s<echo-mode>true</echo-mode>\n", indent)
	}
	if passiveMode {
		fmt.Fprintf(buf, "%s<passive-mode>true</passive-mode>\n", indent)
	}
	return nil
}

// writeBGPXML writes BGP configuration to XML
func writeBGPXML(buf *bytes.Buffer, bgp *config.BGPConfig) error {
	buf.WriteString(`    <bgp>`)
	buf.WriteString("\n")

	if bgp.FlowPeer != "" {
		for _, leaf := range []struct{ name, value string }{{"flowspec-peer", bgp.FlowPeer}, {"flowspec-input", bgp.FlowInput}} {
			fmt.Fprintf(buf, "      <%s>", leaf.name)
			if err := xml.EscapeText(buf, []byte(leaf.value)); err != nil {
				return err
			}
			fmt.Fprintf(buf, "</%s>\n", leaf.name)
		}
	}
	if bgp.RPKICache != "" {
		buf.WriteString("      <rpki-cache>")
		if err := xml.EscapeText(buf, []byte(bgp.RPKICache)); err != nil {
			return err
		}
		buf.WriteString("</rpki-cache>\n")
	}
	if len(bgp.Groups) > 0 {
		for _, groupName := range sortedStringKeys(bgp.Groups) {
			group := bgp.Groups[groupName]
			if group == nil {
				continue
			}
			buf.WriteString(`      <group>`)
			buf.WriteString("\n")

			buf.WriteString(`        <name>`)
			if err := xml.EscapeText(buf, []byte(groupName)); err != nil {
				return err
			}
			buf.WriteString(`</name>`)
			buf.WriteString("\n")

			if group.Type != "" {
				buf.WriteString(`        <type>`)
				if err := xml.EscapeText(buf, []byte(group.Type)); err != nil {
					return err
				}
				buf.WriteString(`</type>`)
				buf.WriteString("\n")
			}

			if group.VPNv4 {
				buf.WriteString("        <inet-vpn>true</inet-vpn>\n")
			}
			if group.VPNv6 {
				buf.WriteString("        <inet6-vpn>true</inet6-vpn>\n")
			}
			if group.Import != "" {
				buf.WriteString(`        <import>`)
				if err := xml.EscapeText(buf, []byte(group.Import)); err != nil {
					return err
				}
				buf.WriteString(`</import>`)
				buf.WriteString("\n")
			}

			if group.Export != "" {
				buf.WriteString(`        <export>`)
				if err := xml.EscapeText(buf, []byte(group.Export)); err != nil {
					return err
				}
				buf.WriteString(`</export>`)
				buf.WriteString("\n")
			}

			// Neighbors
			if len(group.Neighbors) > 0 {
				for _, neighborIP := range sortedStringKeys(group.Neighbors) {
					neighbor := group.Neighbors[neighborIP]
					if neighbor == nil {
						continue
					}
					buf.WriteString(`        <neighbor>`)
					buf.WriteString("\n")

					buf.WriteString(`          <ip>`)
					if err := xml.EscapeText(buf, []byte(neighbor.IP)); err != nil {
						return err
					}
					buf.WriteString(`</ip>`)
					buf.WriteString("\n")

					fmt.Fprintf(buf, "          <peer-as>%d</peer-as>\n", neighbor.PeerAS)

					if neighbor.Description != "" {
						buf.WriteString(`          <description>`)
						if err := xml.EscapeText(buf, []byte(neighbor.Description)); err != nil {
							return err
						}
						buf.WriteString(`</description>`)
						buf.WriteString("\n")
					}

					if neighbor.LocalAddress != "" {
						buf.WriteString(`          <local-address>`)
						if err := xml.EscapeText(buf, []byte(neighbor.LocalAddress)); err != nil {
							return err
						}
						buf.WriteString(`</local-address>`)
						buf.WriteString("\n")
					}

					if neighbor.BFD || neighbor.BFDProfile != "" {
						buf.WriteString(`          <bfd>true</bfd>`)
						buf.WriteString("\n")
					}

					if neighbor.BFDProfile != "" {
						buf.WriteString(`          <bfd-profile>`)
						if err := xml.EscapeText(buf, []byte(neighbor.BFDProfile)); err != nil {
							return err
						}
						buf.WriteString(`</bfd-profile>`)
						buf.WriteString("\n")
					}

					buf.WriteString(`        </neighbor>`)
					buf.WriteString("\n")
				}
			}

			buf.WriteString(`      </group>`)
			buf.WriteString("\n")
		}
	}

	buf.WriteString(`    </bgp>`)
	buf.WriteString("\n")
	return nil
}

func writeEVPNXML(buf *bytes.Buffer, evpn *config.EVPNConfig) error {
	if len(evpn.VNIs) == 0 {
		return nil
	}
	buf.WriteString(`    <evpn>`)
	buf.WriteString("\n")
	for _, vni := range sortedIntKeys(evpn.VNIs) {
		entry := evpn.VNIs[vni]
		if entry == nil {
			continue
		}
		buf.WriteString(`      <vni>`)
		buf.WriteString("\n")
		fmt.Fprintf(buf, "        <id>%d</id>\n", vni)
		if entry.Type != "" {
			buf.WriteString(`        <type>`)
			if err := xml.EscapeText(buf, []byte(entry.Type)); err != nil {
				return err
			}
			buf.WriteString(`</type>`)
			buf.WriteString("\n")
		}
		if entry.BridgeDomain != "" {
			buf.WriteString(`        <bridge-domain>`)
			if err := xml.EscapeText(buf, []byte(entry.BridgeDomain)); err != nil {
				return err
			}
			buf.WriteString(`</bridge-domain>`)
			buf.WriteString("\n")
		}
		if entry.VLANID != 0 {
			fmt.Fprintf(buf, "        <vlan-id>%d</vlan-id>\n", entry.VLANID)
		}
		if entry.InnerVLANID != 0 {
			fmt.Fprintf(buf, "        <inner-vlan-id>%d</inner-vlan-id>\n", entry.InnerVLANID)
		}
		if entry.RoutingInstance != "" {
			buf.WriteString(`        <routing-instance>`)
			if err := xml.EscapeText(buf, []byte(entry.RoutingInstance)); err != nil {
				return err
			}
			buf.WriteString(`</routing-instance>`)
			buf.WriteString("\n")
		}
		if entry.RouteDistinguisher != "" {
			buf.WriteString(`        <route-distinguisher>`)
			if err := xml.EscapeText(buf, []byte(entry.RouteDistinguisher)); err != nil {
				return err
			}
			buf.WriteString(`</route-distinguisher>`)
			buf.WriteString("\n")
		}
		if entry.VRFTarget != "" {
			buf.WriteString(`        <vrf-target>`)
			if err := xml.EscapeText(buf, []byte(entry.VRFTarget)); err != nil {
				return err
			}
			buf.WriteString(`</vrf-target>`)
			buf.WriteString("\n")
		}
		for _, target := range sortedStrings(entry.VRFTargetImport) {
			buf.WriteString(`        <vrf-target-import>`)
			if err := xml.EscapeText(buf, []byte(target)); err != nil {
				return err
			}
			buf.WriteString(`</vrf-target-import>`)
			buf.WriteString("\n")
		}
		for _, target := range sortedStrings(entry.VRFTargetExport) {
			buf.WriteString(`        <vrf-target-export>`)
			if err := xml.EscapeText(buf, []byte(target)); err != nil {
				return err
			}
			buf.WriteString(`</vrf-target-export>`)
			buf.WriteString("\n")
		}
		if entry.SourceInterface != "" {
			buf.WriteString(`        <source-interface>`)
			if err := xml.EscapeText(buf, []byte(entry.SourceInterface)); err != nil {
				return err
			}
			buf.WriteString(`</source-interface>`)
			buf.WriteString("\n")
		}
		if entry.SourceAddress != "" {
			buf.WriteString(`        <source-address>`)
			if err := xml.EscapeText(buf, []byte(entry.SourceAddress)); err != nil {
				return err
			}
			buf.WriteString(`</source-address>`)
			buf.WriteString("\n")
		}
		if entry.MulticastGroup != "" {
			buf.WriteString(`        <multicast-group>`)
			if err := xml.EscapeText(buf, []byte(entry.MulticastGroup)); err != nil {
				return err
			}
			buf.WriteString(`</multicast-group>`)
			buf.WriteString("\n")
		}
		if entry.AccessInterface != "" {
			buf.WriteString(`        <access-interface>`)
			if err := xml.EscapeText(buf, []byte(entry.AccessInterface)); err != nil {
				return err
			}
			buf.WriteString("</access-interface>\n")
		}
		if entry.ESI != "" {
			if err := writeStringListXML(buf, "esi", []string{entry.ESI}, "        "); err != nil {
				return err
			}
		}
		if entry.RedundancyMode != "" {
			if err := writeStringListXML(buf, "redundancy-mode", []string{entry.RedundancyMode}, "        "); err != nil {
				return err
			}
		}
		if entry.DFPreference != 0 {
			fmt.Fprintf(buf, "        <df-preference>%d</df-preference>\n", entry.DFPreference)
		}
		if entry.GatewayAddress != "" {
			buf.WriteString("        <gateway-address>")
			if err := xml.EscapeText(buf, []byte(entry.GatewayAddress)); err != nil {
				return err
			}
			buf.WriteString("</gateway-address>\n")
		}
		if entry.GatewayAddressV6 != "" {
			buf.WriteString("        <gateway-address-v6>")
			if err := xml.EscapeText(buf, []byte(entry.GatewayAddressV6)); err != nil {
				return err
			}
			buf.WriteString("</gateway-address-v6>\n")
		}
		if entry.RemoteVTEP != "" {
			buf.WriteString(`        <remote-vtep>`)
			if err := xml.EscapeText(buf, []byte(entry.RemoteVTEP)); err != nil {
				return err
			}
			buf.WriteString(`</remote-vtep>`)
			buf.WriteString("\n")
		}
		buf.WriteString(`      </vni>`)
		buf.WriteString("\n")
	}
	buf.WriteString(`    </evpn>`)
	buf.WriteString("\n")
	return nil
}

// writeOSPFXML writes OSPF configuration to XML
func writeOSPFXML(buf *bytes.Buffer, element string, ospf *config.OSPFConfig) error {
	fmt.Fprintf(buf, "    <%s>", element)
	buf.WriteString("\n")

	if ospf.RouterID != "" {
		buf.WriteString(`      <router-id>`)
		if err := xml.EscapeText(buf, []byte(ospf.RouterID)); err != nil {
			return err
		}
		buf.WriteString(`</router-id>`)
		buf.WriteString("\n")
	}

	if len(ospf.Areas) > 0 {
		for _, areaName := range sortedStringKeys(ospf.Areas) {
			area := ospf.Areas[areaName]
			if area == nil {
				continue
			}
			buf.WriteString(`      <area>`)
			buf.WriteString("\n")

			buf.WriteString(`        <name>`)
			if err := xml.EscapeText(buf, []byte(areaName)); err != nil {
				return err
			}
			buf.WriteString(`</name>`)
			buf.WriteString("\n")

			buf.WriteString(`        <area-id>`)
			if err := xml.EscapeText(buf, []byte(area.AreaID)); err != nil {
				return err
			}
			buf.WriteString(`</area-id>`)
			buf.WriteString("\n")

			// Interfaces
			if len(area.Interfaces) > 0 {
				for _, ifaceName := range sortedStringKeys(area.Interfaces) {
					ospfIface := area.Interfaces[ifaceName]
					if ospfIface == nil {
						continue
					}
					buf.WriteString(`        <interface>`)
					buf.WriteString("\n")

					buf.WriteString(`          <name>`)
					if err := xml.EscapeText(buf, []byte(ospfIface.Name)); err != nil {
						return err
					}
					buf.WriteString(`</name>`)
					buf.WriteString("\n")

					if ospfIface.Passive {
						buf.WriteString(`          <passive>true</passive>`)
						buf.WriteString("\n")
					}

					if ospfIface.Metric > 0 {
						fmt.Fprintf(buf, "          <metric>%d</metric>\n", ospfIface.Metric)
					}

					if ospfIface.PrioritySet || ospfIface.Priority > 0 {
						fmt.Fprintf(buf, "          <priority>%d</priority>\n", ospfIface.Priority)
					}

					if ospfIface.BFD || ospfIface.BFDProfile != "" {
						buf.WriteString(`          <bfd>true</bfd>`)
						buf.WriteString("\n")
					}

					if ospfIface.BFDProfile != "" {
						buf.WriteString(`          <bfd-profile>`)
						if err := xml.EscapeText(buf, []byte(ospfIface.BFDProfile)); err != nil {
							return err
						}
						buf.WriteString(`</bfd-profile>`)
						buf.WriteString("\n")
					}

					buf.WriteString(`        </interface>`)
					buf.WriteString("\n")
				}
			}

			buf.WriteString(`      </area>`)
			buf.WriteString("\n")
		}
	}

	fmt.Fprintf(buf, "    </%s>", element)
	buf.WriteString("\n")
	return nil
}

func writeMPLSXML(buf *bytes.Buffer, mpls *config.MPLSConfig) error {
	if len(mpls.Interfaces) == 0 {
		return nil
	}
	buf.WriteString(`    <mpls>`)
	buf.WriteString("\n")
	if err := writeStringListXML(buf, "interface", mpls.Interfaces, "      "); err != nil {
		return err
	}
	buf.WriteString(`    </mpls>`)
	buf.WriteString("\n")
	return nil
}

func writeVRRPXML(buf *bytes.Buffer, vrrp *config.VRRPConfig) error {
	if len(vrrp.Groups) == 0 {
		return nil
	}
	buf.WriteString(`    <vrrp>`)
	buf.WriteString("\n")
	for _, name := range sortedStringKeys(vrrp.Groups) {
		group := vrrp.Groups[name]
		if group == nil {
			continue
		}
		buf.WriteString(`      <group>`)
		buf.WriteString("\n")
		buf.WriteString(`        <name>`)
		if err := xml.EscapeText(buf, []byte(name)); err != nil {
			return err
		}
		buf.WriteString(`</name>`)
		buf.WriteString("\n")
		if group.Interface != "" {
			buf.WriteString(`        <interface>`)
			if err := xml.EscapeText(buf, []byte(group.Interface)); err != nil {
				return err
			}
			buf.WriteString(`</interface>`)
			buf.WriteString("\n")
		}
		if group.VirtualAddress != "" {
			buf.WriteString(`        <virtual-address>`)
			if err := xml.EscapeText(buf, []byte(group.VirtualAddress)); err != nil {
				return err
			}
			buf.WriteString(`</virtual-address>`)
			buf.WriteString("\n")
		}
		if group.Priority != 0 {
			fmt.Fprintf(buf, "        <priority>%d</priority>\n", group.Priority)
		}
		if group.AdvertisementIntervalMS != 0 {
			fmt.Fprintf(buf, "        <advertisement-interval-ms>%d</advertisement-interval-ms>\n", group.AdvertisementIntervalMS)
		}
		if group.Preempt || group.PreemptSet {
			fmt.Fprintf(buf, "        <preempt>%t</preempt>\n", group.Preempt)
		}
		buf.WriteString(`      </group>`)
		buf.WriteString("\n")
	}
	buf.WriteString(`    </vrrp>`)
	buf.WriteString("\n")
	return nil
}

func writeClassOfServiceXML(buf *bytes.Buffer, cos *config.ClassOfServiceConfig) error {
	buf.WriteString(`  <class-of-service xmlns="` + ArcaConfigNS + `">`)
	buf.WriteString("\n")

	if len(cos.ForwardingClasses) > 0 {
		buf.WriteString(`    <forwarding-classes>`)
		buf.WriteString("\n")
		for _, name := range sortedStringKeys(cos.ForwardingClasses) {
			fc := cos.ForwardingClasses[name]
			if fc == nil {
				continue
			}
			buf.WriteString(`      <forwarding-class>`)
			buf.WriteString("\n")
			buf.WriteString(`        <name>`)
			if err := xml.EscapeText(buf, []byte(name)); err != nil {
				return err
			}
			buf.WriteString(`</name>`)
			buf.WriteString("\n")
			fmt.Fprintf(buf, "        <queue>%d</queue>\n", fc.Queue)
			buf.WriteString(`      </forwarding-class>`)
			buf.WriteString("\n")
		}
		buf.WriteString(`    </forwarding-classes>`)
		buf.WriteString("\n")
	}

	if len(cos.TrafficControlProfiles) > 0 {
		buf.WriteString(`    <traffic-control-profiles>`)
		buf.WriteString("\n")
		for _, name := range sortedStringKeys(cos.TrafficControlProfiles) {
			profile := cos.TrafficControlProfiles[name]
			if profile == nil {
				continue
			}
			buf.WriteString(`      <traffic-control-profile>`)
			buf.WriteString("\n")
			buf.WriteString(`        <name>`)
			if err := xml.EscapeText(buf, []byte(name)); err != nil {
				return err
			}
			buf.WriteString(`</name>`)
			buf.WriteString("\n")
			if profile.PolicingRate != 0 {
				fmt.Fprintf(buf, "        <policing-rate>%d</policing-rate>\n", profile.PolicingRate)
			}
			if profile.BurstSize != 0 {
				fmt.Fprintf(buf, "        <burst-size>%d</burst-size>\n", profile.BurstSize)
			}
			if profile.MarkDSCP != "" {
				buf.WriteString("        <mark-dscp>")
				if err := xml.EscapeText(buf, []byte(profile.MarkDSCP)); err != nil {
					return err
				}
				buf.WriteString("</mark-dscp>\n")
			}
			if profile.ShapingRate != 0 {
				fmt.Fprintf(buf, "        <shaping-rate>%d</shaping-rate>\n", profile.ShapingRate)
			}
			if profile.SchedulerMap != "" {
				buf.WriteString(`        <scheduler-map>`)
				if err := xml.EscapeText(buf, []byte(profile.SchedulerMap)); err != nil {
					return err
				}
				buf.WriteString(`</scheduler-map>`)
				buf.WriteString("\n")
			}
			if profile.PriorityDSCP != "" {
				buf.WriteString("        <priority-dscp>")
				if err := xml.EscapeText(buf, []byte(profile.PriorityDSCP)); err != nil {
					return err
				}
				buf.WriteString("</priority-dscp>\n")
			}
			if profile.PriorityRate != 0 {
				fmt.Fprintf(buf, "        <priority-rate>%d</priority-rate>\n", profile.PriorityRate)
			}
			if profile.DefaultRate != 0 {
				fmt.Fprintf(buf, "        <default-rate>%d</default-rate>\n", profile.DefaultRate)
			}
			buf.WriteString(`      </traffic-control-profile>`)
			buf.WriteString("\n")
		}
		buf.WriteString(`    </traffic-control-profiles>`)
		buf.WriteString("\n")
	}

	if len(cos.Interfaces) > 0 {
		buf.WriteString(`    <interfaces>`)
		buf.WriteString("\n")
		for _, name := range sortedStringKeys(cos.Interfaces) {
			iface := cos.Interfaces[name]
			if iface == nil {
				continue
			}
			buf.WriteString(`      <interface>`)
			buf.WriteString("\n")
			buf.WriteString(`        <name>`)
			if err := xml.EscapeText(buf, []byte(name)); err != nil {
				return err
			}
			buf.WriteString(`</name>`)
			buf.WriteString("\n")
			if iface.OutputTrafficControlProfile != "" {
				buf.WriteString(`        <output-traffic-control-profile>`)
				if err := xml.EscapeText(buf, []byte(iface.OutputTrafficControlProfile)); err != nil {
					return err
				}
				buf.WriteString(`</output-traffic-control-profile>`)
				buf.WriteString("\n")
			}
			buf.WriteString(`      </interface>`)
			buf.WriteString("\n")
		}
		buf.WriteString(`    </interfaces>`)
		buf.WriteString("\n")
	}

	buf.WriteString(`  </class-of-service>`)
	buf.WriteString("\n")
	return nil
}

func writeSecurityXML(buf *bytes.Buffer, security *config.SecurityConfig) error {
	if (security.NETCONF == nil || security.NETCONF.SSH == nil || security.NETCONF.SSH.Port == 0) && security.RateLimit == nil {
		return nil
	}

	buf.WriteString(`  <security xmlns="` + ArcaConfigNS + `">`)
	buf.WriteString("\n")
	if security.NETCONF != nil && security.NETCONF.SSH != nil && security.NETCONF.SSH.Port != 0 {
		buf.WriteString(`    <netconf>`)
		buf.WriteString("\n")
		buf.WriteString(`      <ssh>`)
		buf.WriteString("\n")
		fmt.Fprintf(buf, "        <port>%d</port>\n", security.NETCONF.SSH.Port)
		buf.WriteString(`      </ssh>`)
		buf.WriteString("\n")
		buf.WriteString(`    </netconf>`)
		buf.WriteString("\n")
	}
	if security.RateLimit != nil {
		buf.WriteString(`    <rate-limit>`)
		buf.WriteString("\n")
		if security.RateLimit.PerIP != 0 {
			fmt.Fprintf(buf, "      <per-ip>%d</per-ip>\n", security.RateLimit.PerIP)
		}
		if security.RateLimit.PerUser != 0 {
			fmt.Fprintf(buf, "      <per-user>%d</per-user>\n", security.RateLimit.PerUser)
		}
		buf.WriteString(`    </rate-limit>`)
		buf.WriteString("\n")
	}
	buf.WriteString(`  </security>`)
	buf.WriteString("\n")
	return nil
}

// filterMatches is now implemented in xpath_filter.go
// This placeholder is kept for reference only

type xmlOSPFProtocol struct {
	RouterID string `xml:"router-id"`
	Areas    []struct {
		Name       string `xml:"name"`
		AreaID     string `xml:"area-id"`
		Interfaces []struct {
			Name       string `xml:"name"`
			Passive    bool   `xml:"passive"`
			Metric     int    `xml:"metric"`
			Priority   *int   `xml:"priority"`
			BFD        bool   `xml:"bfd"`
			BFDProfile string `xml:"bfd-profile"`
		} `xml:"interface"`
	} `xml:"area"`
}

type xmlBFDProtocol struct {
	Profiles []struct {
		Name             string `xml:"name"`
		DetectMultiplier int    `xml:"detect-multiplier"`
		ReceiveInterval  int    `xml:"receive-interval"`
		TransmitInterval int    `xml:"transmit-interval"`
		EchoMode         bool   `xml:"echo-mode"`
		PassiveMode      bool   `xml:"passive-mode"`
	} `xml:"profile"`
	Peers []struct {
		Address          string `xml:"address"`
		LocalAddress     string `xml:"local-address"`
		Interface        string `xml:"interface"`
		VRF              string `xml:"vrf"`
		Multihop         bool   `xml:"multihop"`
		Profile          string `xml:"profile"`
		DetectMultiplier int    `xml:"detect-multiplier"`
		ReceiveInterval  int    `xml:"receive-interval"`
		TransmitInterval int    `xml:"transmit-interval"`
		EchoMode         bool   `xml:"echo-mode"`
		PassiveMode      bool   `xml:"passive-mode"`
		Shutdown         bool   `xml:"shutdown"`
	} `xml:"peer"`
}

type xmlObservation struct {
	Name   string `xml:"name"`
	Family string `xml:"family"`
}

type xmlIPFIX struct {
	*config.IPFIX
	IPv4         []string         `xml:"interface"`
	Observations []xmlObservation `xml:"observation"`
}

// Zero represents an omitted tag internally. Reject an explicit zero before
// it can turn a tagged service into an untagged access port.
type xmlDFPreference uint16

func (pref *xmlDFPreference) UnmarshalText(text []byte) error {
	n, err := strconv.ParseUint(strings.TrimSpace(string(text)), 10, 16)
	if err != nil || n == 0 {
		return fmt.Errorf("DF preference must be between 1 and 65535")
	}
	*pref = xmlDFPreference(n)
	return nil
}

type xmlVLANID int

func (id *xmlVLANID) UnmarshalText(text []byte) error {
	n, err := strconv.Atoi(strings.TrimSpace(string(text)))
	if err != nil || n < 1 || n > 4094 {
		return fmt.Errorf("VLAN ID must be between 1 and 4094")
	}
	*id = xmlVLANID(n)
	return nil
}

type xmlFilter struct {
	XMLName xml.Name            `xml:"filter"`
	Family  string              `xml:"family"`
	Name    string              `xml:"name"`
	Terms   []config.FilterTerm `xml:"term"`
}

type xmlEVPNProtocol struct {
	VNIs []struct {
		ID                 int             `xml:"id"`
		Type               string          `xml:"type"`
		BridgeDomain       string          `xml:"bridge-domain"`
		VLANID             xmlVLANID       `xml:"vlan-id"`
		InnerVLANID        xmlVLANID       `xml:"inner-vlan-id"`
		RoutingInstance    string          `xml:"routing-instance"`
		RouteDistinguisher string          `xml:"route-distinguisher"`
		VRFTarget          string          `xml:"vrf-target"`
		VRFTargetImport    []string        `xml:"vrf-target-import"`
		VRFTargetExport    []string        `xml:"vrf-target-export"`
		SourceInterface    string          `xml:"source-interface"`
		SourceAddress      string          `xml:"source-address"`
		MulticastGroup     string          `xml:"multicast-group"`
		RemoteVTEP         string          `xml:"remote-vtep"`
		AccessInterface    string          `xml:"access-interface"`
		ESI                string          `xml:"esi"`
		RedundancyMode     string          `xml:"redundancy-mode"`
		DFPreference       xmlDFPreference `xml:"df-preference"`
		GatewayAddress     string          `xml:"gateway-address"`
		GatewayAddressV6   string          `xml:"gateway-address-v6"`
	} `xml:"vni"`
}

func bfdConfigFromXML(bfd *xmlBFDProtocol) *config.BFDConfig {
	if bfd == nil {
		return nil
	}
	cfgBFD := &config.BFDConfig{
		Profiles: make(map[string]*config.BFDProfile),
		Peers:    make(map[string]*config.BFDPeer),
	}
	for _, profile := range bfd.Profiles {
		cfgBFD.Profiles[profile.Name] = &config.BFDProfile{
			Name:             profile.Name,
			DetectMultiplier: profile.DetectMultiplier,
			ReceiveInterval:  profile.ReceiveInterval,
			TransmitInterval: profile.TransmitInterval,
			EchoMode:         profile.EchoMode,
			PassiveMode:      profile.PassiveMode,
		}
	}
	for _, peer := range bfd.Peers {
		cfgBFD.Peers[peer.Address] = &config.BFDPeer{
			Address:          peer.Address,
			LocalAddress:     peer.LocalAddress,
			Interface:        peer.Interface,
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
	}
	return cfgBFD
}

func evpnConfigFromXML(evpn *xmlEVPNProtocol) *config.EVPNConfig {
	if evpn == nil {
		return nil
	}
	cfgEVPN := &config.EVPNConfig{VNIs: make(map[int]*config.EVPNVNI)}
	for _, vni := range evpn.VNIs {
		cfgEVPN.VNIs[vni.ID] = &config.EVPNVNI{
			VNI:                vni.ID,
			Type:               vni.Type,
			BridgeDomain:       vni.BridgeDomain,
			VLANID:             int(vni.VLANID),
			InnerVLANID:        int(vni.InnerVLANID),
			RoutingInstance:    vni.RoutingInstance,
			RouteDistinguisher: vni.RouteDistinguisher,
			VRFTarget:          vni.VRFTarget,
			VRFTargetImport:    append([]string(nil), vni.VRFTargetImport...),
			VRFTargetExport:    append([]string(nil), vni.VRFTargetExport...),
			SourceInterface:    vni.SourceInterface,
			SourceAddress:      vni.SourceAddress,
			MulticastGroup:     vni.MulticastGroup,
			RemoteVTEP:         vni.RemoteVTEP,
			AccessInterface:    vni.AccessInterface,
			ESI:                vni.ESI,
			RedundancyMode:     vni.RedundancyMode,
			DFPreference:       int(vni.DFPreference),
			GatewayAddress:     vni.GatewayAddress,
			GatewayAddressV6:   vni.GatewayAddressV6,
		}
	}
	return cfgEVPN
}

func ospfConfigFromXML(ospf *xmlOSPFProtocol) *config.OSPFConfig {
	if ospf == nil {
		return nil
	}
	cfgOSPF := &config.OSPFConfig{
		RouterID: ospf.RouterID,
		Areas:    make(map[string]*config.OSPFArea),
	}
	for _, area := range ospf.Areas {
		cfgArea := &config.OSPFArea{
			AreaID:     area.AreaID,
			Interfaces: make(map[string]*config.OSPFInterface),
		}
		for _, ospfIface := range area.Interfaces {
			priority := 0
			prioritySet := false
			if ospfIface.Priority != nil {
				priority = *ospfIface.Priority
				prioritySet = true
			}
			cfgArea.Interfaces[ospfIface.Name] = &config.OSPFInterface{
				Name:        ospfIface.Name,
				Passive:     ospfIface.Passive,
				Metric:      ospfIface.Metric,
				Priority:    priority,
				PrioritySet: prioritySet,
				BFD:         ospfIface.BFD || ospfIface.BFDProfile != "",
				BFDProfile:  ospfIface.BFDProfile,
			}
		}
		cfgOSPF.Areas[area.Name] = cfgArea
	}
	return cfgOSPF
}

// XMLToConfig converts NETCONF XML to internal config structure.
func XMLToConfig(xmlData []byte, defaultOp DefaultOperation) (*config.Config, error) {
	// Security: Validate size
	if len(xmlData) > MaxXMLSize {
		return nil, NewRPCError(ErrorTypeProtocol, ErrorTagInvalidValue,
			fmt.Sprintf("XML size exceeds maximum (%d bytes)", MaxXMLSize)).
			WithPath("/rpc/edit-config/config").
			WithAppTag("size-limit")
	}

	// Security: DTD/ENTITY check before normalizing fragments.
	if err := ValidateXMLSecurity(xmlData); err != nil {
		return nil, err
	}

	normalizedXML, err := normalizeConfigXML(xmlData)
	if err != nil {
		return nil, err
	}
	if err := validateConfigXMLAllowlist(normalizedXML); err != nil {
		return nil, err
	}

	// Parse XML structure with allowlist validation
	var root struct {
		XMLName xml.Name `xml:"config"`
		System  *struct {
			HostName          string  `xml:"host-name"`
			MaxConfigurations *string `xml:"configuration-database>max-configurations"`
			Services          *struct {
				WebUI *struct {
					Enabled       bool   `xml:"enabled"`
					ListenAddress string `xml:"listen-address"`
					Port          int    `xml:"port"`
				} `xml:"web-ui"`
				Prometheus *struct {
					Enabled       bool   `xml:"enabled"`
					ListenAddress string `xml:"listen-address"`
					Port          int    `xml:"port"`
				} `xml:"prometheus"`
				SNMP *struct {
					Enabled       bool   `xml:"enabled"`
					ListenAddress string `xml:"listen-address"`
					Port          int    `xml:"port"`
					Community     string `xml:"community"`
				} `xml:"snmp"`
			} `xml:"services"`
		} `xml:"system"`
		Chassis *struct {
			Cluster *struct {
				Enabled bool `xml:"enabled"`
				Nodes   []struct {
					Name     string `xml:"name"`
					Address  string `xml:"address"`
					Priority int    `xml:"priority"`
				} `xml:"node"`
				Sync *struct {
					Etcd *struct {
						Endpoints []string `xml:"endpoint"`
					} `xml:"etcd"`
				} `xml:"sync"`
			} `xml:"cluster"`
		} `xml:"chassis"`
		Firewall []xmlFilter `xml:"firewall>filter"`
		NAT44    *struct {
			Inside     string   `xml:"inside-interface"`
			Outside    string   `xml:"outside-interface"`
			Pool       []string `xml:"pool-address"`
			Sessions   *uint32  `xml:"session-limit"`
			UDPTimeout *uint32  `xml:"udp-timeout"`
		} `xml:"forwarding-options>nat44"`
		NAT64 *struct {
			Inside     string   `xml:"inside-interface"`
			Outside    string   `xml:"outside-interface"`
			Pool       []string `xml:"pool-address"`
			UDPTimeout *uint32  `xml:"udp-timeout"`
		} `xml:"forwarding-options>nat64"`
		IPFIX *struct {
			Source       string           `xml:"source-address"`
			Collector    string           `xml:"collector-address"`
			IPv4         []string         `xml:"interface"`
			Observations []xmlObservation `xml:"observation"`
			Port         *uint16          `xml:"collector-port"`
		} `xml:"forwarding-options>ipfix"`
		Interfaces []struct {
			Aggregate   string `xml:"aggregate"`
			LACP        string `xml:"lacp"`
			Name        string `xml:"name"`
			Description string `xml:"description"`
			Units       []struct {
				VLANID xmlVLANID `xml:"vlan-id"`
				Name   int       `xml:"name"`
				Family []struct {
					Input     string   `xml:"input"`
					Output    string   `xml:"output"`
					Name      string   `xml:"name"`
					Addresses []string `xml:"address"`
				} `xml:"family"`
			} `xml:"unit"`
		} `xml:"interfaces>interface"`
		Routing *struct {
			RouterID         string `xml:"router-id"`
			AutonomousSystem uint32 `xml:"autonomous-system"`
			StaticRoutes     []struct {
				Prefix      string `xml:"prefix"`
				NextHop     string `xml:"next-hop"`
				Distance    int    `xml:"distance"`
				BFD         bool   `xml:"bfd"`
				BFDProfile  string `xml:"bfd-profile"`
				BFDSource   string `xml:"bfd-source"`
				BFDMultihop bool   `xml:"bfd-multihop"`
			} `xml:"static-routes>route"`
		} `xml:"routing"`
		RoutingInstances []struct {
			Name               string   `xml:"name"`
			InstanceType       string   `xml:"instance-type"`
			RouteDistinguisher string   `xml:"route-distinguisher"`
			VRFTarget          string   `xml:"vrf-target"`
			VRFTargetImport    []string `xml:"vrf-target-import"`
			VRFTargetExport    []string `xml:"vrf-target-export"`
			VRFImport          []string `xml:"vrf-import"`
			VRFExport          []string `xml:"vrf-export"`
			Interfaces         []string `xml:"interface"`
		} `xml:"routing-instances>instance"`
		Protocols *struct {
			BFD *xmlBFDProtocol `xml:"bfd"`
			BGP *struct {
				RPKICache string `xml:"rpki-cache"`
				FlowPeer  string `xml:"flowspec-peer"`
				FlowInput string `xml:"flowspec-input"`
				Groups    []struct {
					Name      string `xml:"name"`
					Type      string `xml:"type"`
					VPNv4     bool   `xml:"inet-vpn"`
					VPNv6     bool   `xml:"inet6-vpn"`
					Import    string `xml:"import"`
					Export    string `xml:"export"`
					Neighbors []struct {
						IP           string `xml:"ip"`
						PeerAS       uint32 `xml:"peer-as"`
						Description  string `xml:"description"`
						LocalAddress string `xml:"local-address"`
						BFD          bool   `xml:"bfd"`
						BFDProfile   string `xml:"bfd-profile"`
					} `xml:"neighbor"`
				} `xml:"group"`
			} `xml:"bgp"`
			EVPN           *xmlEVPNProtocol             `xml:"evpn"`
			OSPF           *xmlOSPFProtocol             `xml:"ospf"`
			OSPF3          *xmlOSPFProtocol             `xml:"ospf3"`
			ISIS           *config.ISISConfig           `xml:"isis"`
			SegmentRouting *config.SegmentRoutingConfig `xml:"segment-routing"`
			LDP            *config.LDPConfig            `xml:"ldp"`
			MPLS           *struct {
				Interfaces []string `xml:"interface"`
			} `xml:"mpls"`
			VRRP *struct {
				Groups []struct {
					Name                    string `xml:"name"`
					Interface               string `xml:"interface"`
					VirtualAddress          string `xml:"virtual-address"`
					Priority                int    `xml:"priority"`
					AdvertisementIntervalMS *int   `xml:"advertisement-interval-ms"`
					Preempt                 *bool  `xml:"preempt"`
				} `xml:"group"`
			} `xml:"vrrp"`
		} `xml:"protocols"`
		ClassOfService *struct {
			ForwardingClasses []struct {
				Name  string `xml:"name"`
				Queue int    `xml:"queue"`
			} `xml:"forwarding-classes>forwarding-class"`
			TrafficControlProfiles []struct {
				config.OutputPolicer
				PriorityDSCP *string `xml:"priority-dscp"`
				PriorityRate *uint64 `xml:"priority-rate"`
				DefaultRate  *uint64 `xml:"default-rate"`
				Name         string  `xml:"name"`
				ShapingRate  uint64  `xml:"shaping-rate"`
				SchedulerMap string  `xml:"scheduler-map"`
			} `xml:"traffic-control-profiles>traffic-control-profile"`
			Interfaces []struct {
				Name                        string `xml:"name"`
				OutputTrafficControlProfile string `xml:"output-traffic-control-profile"`
			} `xml:"interfaces>interface"`
		} `xml:"class-of-service"`
		Security *struct {
			NETCONF *struct {
				SSH *struct {
					Port int `xml:"port"`
				} `xml:"ssh"`
			} `xml:"netconf"`
			RateLimit *struct {
				PerIP   int `xml:"per-ip"`
				PerUser int `xml:"per-user"`
			} `xml:"rate-limit"`
		} `xml:"security"`
	}

	// Parse with strict settings
	decoder := xml.NewDecoder(bytes.NewReader(normalizedXML))
	decoder.Strict = true
	decoder.Entity = nil

	if err := decoder.Decode(&root); err != nil {
		return nil, NewRPCError(ErrorTypeRPC, ErrorTagMalformedMessage,
			fmt.Sprintf("failed to parse config XML: %v", err)).
			WithPath("/rpc/edit-config/config")
	}

	// Convert to config.Config
	cfg := config.NewConfig()

	// System
	if root.System != nil {
		cfg.System = &config.SystemConfig{
			HostName: root.System.HostName,
		}
		if value := root.System.MaxConfigurations; value != nil {
			n, err := config.ParseMaxConfigurations(strings.TrimSpace(*value))
			if err != nil {
				return nil, NewRPCError(ErrorTypeApplication, ErrorTagInvalidValue, err.Error())
			}
			cfg.System.ConfigurationDatabase = &config.ConfigurationDatabase{MaxConfigurations: n}
		}
		if root.System.Services != nil {
			cfg.System.Services = &config.SystemServicesConfig{}
			if root.System.Services.WebUI != nil {
				cfg.System.Services.WebUI = &config.WebUIConfig{
					Enabled:       root.System.Services.WebUI.Enabled,
					ListenAddress: root.System.Services.WebUI.ListenAddress,
					Port:          root.System.Services.WebUI.Port,
				}
			}
			if root.System.Services.Prometheus != nil {
				cfg.System.Services.Prometheus = &config.PrometheusConfig{
					Enabled:       root.System.Services.Prometheus.Enabled,
					ListenAddress: root.System.Services.Prometheus.ListenAddress,
					Port:          root.System.Services.Prometheus.Port,
				}
			}
			if root.System.Services.SNMP != nil {
				cfg.System.Services.SNMP = &config.SNMPConfig{
					Enabled:       root.System.Services.SNMP.Enabled,
					ListenAddress: root.System.Services.SNMP.ListenAddress,
					Port:          root.System.Services.SNMP.Port,
					Community:     root.System.Services.SNMP.Community,
				}
			}
		}
	}

	// Chassis
	if root.Chassis != nil && root.Chassis.Cluster != nil {
		cfg.Chassis = &config.ChassisConfig{
			Cluster: &config.ClusterConfig{
				Enabled: root.Chassis.Cluster.Enabled,
				Nodes:   make(map[string]*config.ClusterNode),
			},
		}
		for _, node := range root.Chassis.Cluster.Nodes {
			cfg.Chassis.Cluster.Nodes[node.Name] = &config.ClusterNode{
				Name:     node.Name,
				Address:  node.Address,
				Priority: node.Priority,
			}
		}
		if root.Chassis.Cluster.Sync != nil && root.Chassis.Cluster.Sync.Etcd != nil {
			cfg.Chassis.Cluster.Sync = &config.ClusterSyncConfig{
				Etcd: &config.EtcdSyncConfig{
					Endpoints: append([]string(nil), root.Chassis.Cluster.Sync.Etcd.Endpoints...),
				},
			}
		}
	}

	// Interfaces
	if n := root.NAT64; n != nil {
		cfg.NAT64 = &config.NAT64{Inside: n.Inside, Outside: n.Outside, Pool: n.Pool}
		if n.UDPTimeout != nil {
			if *n.UDPTimeout == 0 || *n.UDPTimeout > 86400 {
				return nil, NewRPCError(ErrorTypeProtocol, ErrorTagInvalidValue, "invalid NAT64 udp-timeout")
			}
			cfg.NAT64.UDPTimeout = *n.UDPTimeout
		}
	}
	if n := root.NAT44; n != nil {
		cfg.NAT44 = &config.NAT44{Inside: n.Inside, Outside: n.Outside, Pool: n.Pool}
		if n.Sessions != nil {
			if *n.Sessions == 0 || *n.Sessions > 65536 {
				return nil, NewRPCError(ErrorTypeProtocol, ErrorTagInvalidValue, "invalid NAT44 session-limit")
			}
			cfg.NAT44.Sessions = *n.Sessions
		}
		if n.UDPTimeout != nil {
			if *n.UDPTimeout == 0 || *n.UDPTimeout > 86400 {
				return nil, NewRPCError(ErrorTypeProtocol, ErrorTagInvalidValue, "invalid NAT44 udp-timeout")
			}
			cfg.NAT44.UDPTimeout = *n.UDPTimeout
		}
	}
	if f := root.IPFIX; f != nil {
		cfg.IPFIX = &config.IPFIX{Source: f.Source, Collector: f.Collector, Interfaces: map[string]string{}}
		for _, name := range f.IPv4 {
			f.Observations = append(f.Observations, xmlObservation{Name: name, Family: "inet"})
		}
		for _, o := range f.Observations {
			if o.Name == "" || cfg.IPFIX.Interfaces[o.Name] != "" || (o.Family != "inet" && o.Family != "inet6" && o.Family != "dual") {
				return nil, NewRPCError(ErrorTypeProtocol, ErrorTagInvalidValue, "missing, invalid or duplicate IPFIX observation")
			}
			cfg.IPFIX.Interfaces[o.Name] = o.Family
		}
		if f.Port != nil {
			if *f.Port == 0 {
				return nil, NewRPCError(ErrorTypeProtocol, ErrorTagInvalidValue, "IPFIX port must be between 1 and 65535")
			}
			cfg.IPFIX.Port = *f.Port
		}
	}
	for _, filter := range root.Firewall {
		if cfg.Firewall == nil {
			cfg.Firewall = make(config.Firewall)
		}
		key := filter.Family + "/" + filter.Name
		if _, exists := cfg.Firewall[key]; exists {
			return nil, NewRPCError(ErrorTypeProtocol, ErrorTagInvalidValue, "duplicate filter")
		}
		cfg.Firewall[key] = filter.Terms
	}
	for _, iface := range root.Interfaces {
		cfgIface := cfg.GetOrCreateInterface(iface.Name)
		cfgIface.Description = iface.Description
		if iface.LACP != "" && iface.LACP != "active" && iface.LACP != "passive" {
			return nil, NewRPCError(ErrorTypeProtocol, ErrorTagInvalidValue, "expected lacp active or passive")
		}
		cfgIface.LACP, cfgIface.Aggregate = iface.LACP != "", iface.Aggregate
		cfgIface.LACPPassive = iface.LACP == "passive"

		for _, unit := range iface.Units {
			cfgUnit := cfgIface.GetOrCreateUnit(unit.Name)
			cfgUnit.VLANID = int(unit.VLANID)

			for _, family := range unit.Family {
				cfgFamily := cfgUnit.GetOrCreateFamily(family.Name)
				cfgFamily.Input, cfgFamily.Output = family.Input, family.Output
				cfgFamily.Addresses = append(cfgFamily.Addresses, family.Addresses...)
			}
		}
	}

	// Routing options
	if root.Routing != nil {
		cfg.RoutingOptions = &config.RoutingOptions{
			RouterID:         root.Routing.RouterID,
			AutonomousSystem: root.Routing.AutonomousSystem,
		}

		for _, route := range root.Routing.StaticRoutes {
			cfg.RoutingOptions.StaticRoutes = append(cfg.RoutingOptions.StaticRoutes,
				&config.StaticRoute{
					Prefix:      route.Prefix,
					NextHop:     route.NextHop,
					Distance:    route.Distance,
					BFD:         route.BFD || route.BFDProfile != "" || route.BFDSource != "" || route.BFDMultihop,
					BFDProfile:  route.BFDProfile,
					BFDSource:   route.BFDSource,
					BFDMultihop: route.BFDMultihop,
				})
		}
	}

	// Routing instances
	if len(root.RoutingInstances) > 0 {
		cfg.RoutingInstances = make(map[string]*config.RoutingInstance)
		for _, instance := range root.RoutingInstances {
			cfg.RoutingInstances[instance.Name] = &config.RoutingInstance{
				Name:               instance.Name,
				InstanceType:       instance.InstanceType,
				RouteDistinguisher: instance.RouteDistinguisher,
				VRFTarget:          instance.VRFTarget,
				VRFTargetImport:    append([]string(nil), instance.VRFTargetImport...),
				VRFTargetExport:    append([]string(nil), instance.VRFTargetExport...),
				VRFImport:          append([]string(nil), instance.VRFImport...),
				VRFExport:          append([]string(nil), instance.VRFExport...),
				Interfaces:         append([]string(nil), instance.Interfaces...),
			}
		}
	}

	// Protocols
	if root.Protocols != nil {
		cfg.Protocols = &config.ProtocolConfig{}

		if root.Protocols.BFD != nil {
			cfg.Protocols.BFD = bfdConfigFromXML(root.Protocols.BFD)
		}

		// BGP
		if root.Protocols.BGP != nil {
			cfg.Protocols.BGP = &config.BGPConfig{
				RPKICache: root.Protocols.BGP.RPKICache,
				FlowPeer:  root.Protocols.BGP.FlowPeer,
				FlowInput: root.Protocols.BGP.FlowInput,
				Groups:    make(map[string]*config.BGPGroup),
			}

			for _, group := range root.Protocols.BGP.Groups {
				cfgGroup := &config.BGPGroup{
					VPNv4:     group.VPNv4,
					VPNv6:     group.VPNv6,
					Type:      group.Type,
					Import:    group.Import,
					Export:    group.Export,
					Neighbors: make(map[string]*config.BGPNeighbor),
				}

				for _, neighbor := range group.Neighbors {
					cfgGroup.Neighbors[neighbor.IP] = &config.BGPNeighbor{
						IP:           neighbor.IP,
						PeerAS:       neighbor.PeerAS,
						Description:  neighbor.Description,
						LocalAddress: neighbor.LocalAddress,
						BFD:          neighbor.BFD || neighbor.BFDProfile != "",
						BFDProfile:   neighbor.BFDProfile,
					}
				}

				cfg.Protocols.BGP.Groups[group.Name] = cfgGroup
			}
		}

		if root.Protocols.EVPN != nil {
			cfg.Protocols.EVPN = evpnConfigFromXML(root.Protocols.EVPN)
		}

		// OSPF
		if root.Protocols.OSPF != nil {
			cfg.Protocols.OSPF = ospfConfigFromXML(root.Protocols.OSPF)
		}
		if root.Protocols.OSPF3 != nil {
			cfg.Protocols.OSPF3 = ospfConfigFromXML(root.Protocols.OSPF3)
		}

		cfg.Protocols.ISIS = root.Protocols.ISIS
		cfg.Protocols.SegmentRouting = root.Protocols.SegmentRouting
		cfg.Protocols.LDP = root.Protocols.LDP
		// MPLS
		if root.Protocols.MPLS != nil {
			cfg.Protocols.MPLS = &config.MPLSConfig{
				Interfaces: append([]string(nil), root.Protocols.MPLS.Interfaces...),
			}
		}

		// VRRP
		if root.Protocols.VRRP != nil {
			cfg.Protocols.VRRP = &config.VRRPConfig{
				Groups: make(map[string]*config.VRRPGroup),
			}
			for _, group := range root.Protocols.VRRP.Groups {
				var interval int
				if group.AdvertisementIntervalMS != nil {
					interval = *group.AdvertisementIntervalMS
					if !config.ValidVRRPInterval(interval) {
						return nil, fmt.Errorf("VRRP group %s: advertisement-interval-ms must be 10-40950 in steps of 10", group.Name)
					}
				}
				cfg.Protocols.VRRP.Groups[group.Name] = &config.VRRPGroup{
					AdvertisementIntervalMS: interval,
					Name:                    group.Name,
					Interface:               group.Interface,
					VirtualAddress:          group.VirtualAddress,
					Priority:                group.Priority,
					Preempt:                 group.Preempt != nil && *group.Preempt,
					PreemptSet:              group.Preempt != nil,
				}
			}
		}
	}

	// Class of service
	if root.ClassOfService != nil {
		cfg.ClassOfService = &config.ClassOfServiceConfig{
			ForwardingClasses:      make(map[string]*config.ForwardingClass),
			TrafficControlProfiles: make(map[string]*config.TrafficControlProfile),
			Interfaces:             make(map[string]*config.CoSInterface),
		}
		for _, fc := range root.ClassOfService.ForwardingClasses {
			cfg.ClassOfService.ForwardingClasses[fc.Name] = &config.ForwardingClass{
				Name:  fc.Name,
				Queue: fc.Queue,
			}
		}
		for _, profile := range root.ClassOfService.TrafficControlProfiles {
			var classes config.HTBClasses
			if profile.PriorityDSCP != nil {
				dscp, err := strconv.ParseUint(*profile.PriorityDSCP, 10, 6)
				if err != nil {
					return nil, NewRPCError(ErrorTypeProtocol, ErrorTagInvalidValue, "priority-dscp must be 0–63")
				}
				classes.PriorityDSCP = strconv.FormatUint(dscp, 10)
			}
			if profile.PriorityRate != nil {
				classes.PriorityRate = *profile.PriorityRate
			}
			if profile.DefaultRate != nil {
				classes.DefaultRate = *profile.DefaultRate
			}
			if (profile.PriorityRate != nil && classes.PriorityRate == 0) || (profile.DefaultRate != nil && classes.DefaultRate == 0) {
				return nil, NewRPCError(ErrorTypeProtocol, ErrorTagInvalidValue, "class rates must be positive")
			}
			cfg.ClassOfService.TrafficControlProfiles[profile.Name] = &config.TrafficControlProfile{
				OutputPolicer: profile.OutputPolicer,
				HTBClasses:    classes,
				Name:          profile.Name,
				ShapingRate:   profile.ShapingRate,
				SchedulerMap:  profile.SchedulerMap,
			}
		}
		for _, iface := range root.ClassOfService.Interfaces {
			cfg.ClassOfService.Interfaces[iface.Name] = &config.CoSInterface{
				Name:                        iface.Name,
				OutputTrafficControlProfile: iface.OutputTrafficControlProfile,
			}
		}
	}

	// Security
	if root.Security != nil {
		cfg.Security = &config.SecurityConfig{}
		if root.Security.NETCONF != nil && root.Security.NETCONF.SSH != nil {
			cfg.Security.NETCONF = &config.NETCONFConfig{
				SSH: &config.NETCONFSSHConfig{
					Port: root.Security.NETCONF.SSH.Port,
				},
			}
		}
		if root.Security.RateLimit != nil {
			cfg.Security.RateLimit = &config.RateLimitConfig{
				PerIP:   root.Security.RateLimit.PerIP,
				PerUser: root.Security.RateLimit.PerUser,
			}
		}
	}

	// Validate depth and element count
	if err := ValidateConfig(cfg); err != nil {
		return nil, err
	}

	return cfg, nil
}

var allowedConfigElementPaths = map[string]struct{}{
	"config/system/configuration-database":                    {},
	"config/system/configuration-database/max-configurations": {},

	"config/interfaces/interface/aggregate":              {},
	"config/interfaces/interface/lacp":                   {},
	"config/interfaces/interface/unit/vlan-id":           {},
	"config/interfaces/interface/unit/family/input":      {},
	"config/interfaces/interface/unit/family/output":     {},
	"config/forwarding-options":                          {},
	"config/forwarding-options/nat44":                    {},
	"config/forwarding-options/nat64":                    {},
	"config/forwarding-options/nat64/inside-interface":   {},
	"config/forwarding-options/nat64/outside-interface":  {},
	"config/forwarding-options/nat64/pool-address":       {},
	"config/forwarding-options/nat64/udp-timeout":        {},
	"config/forwarding-options/nat44/inside-interface":   {},
	"config/forwarding-options/nat44/outside-interface":  {},
	"config/forwarding-options/nat44/pool-address":       {},
	"config/forwarding-options/nat44/session-limit":      {},
	"config/forwarding-options/nat44/udp-timeout":        {},
	"config/forwarding-options/ipfix":                    {},
	"config/forwarding-options/ipfix/observation":        {},
	"config/forwarding-options/ipfix/observation/name":   {},
	"config/forwarding-options/ipfix/observation/family": {},
	"config/forwarding-options/ipfix/interface":          {},
	"config/forwarding-options/ipfix/source-address":     {},
	"config/forwarding-options/ipfix/collector-address":  {},
	"config/forwarding-options/ipfix/collector-port":     {},
	"config/firewall/filter/family":                      {},
	"config/firewall/filter/name":                        {},
	"config/firewall/filter/term/name":                   {},
	"config/firewall/filter/term/source-address":         {},
	"config/firewall/filter/term/destination-address":    {},
	"config/firewall/filter/term/protocol":               {},
	"config/firewall/filter/term/source-port":            {},
	"config/firewall/filter/term/destination-port":       {},
	"config/firewall/filter/term/action":                 {},
	"config/firewall":                                    {},
	"config/firewall/filter":                             {},
	"config/firewall/filter/term":                        {},
	"config":                                             {},

	"config/system":                                    {},
	"config/system/host-name":                          {},
	"config/system/services":                           {},
	"config/system/services/web-ui":                    {},
	"config/system/services/web-ui/enabled":            {},
	"config/system/services/web-ui/listen-address":     {},
	"config/system/services/web-ui/port":               {},
	"config/system/services/prometheus":                {},
	"config/system/services/prometheus/enabled":        {},
	"config/system/services/prometheus/listen-address": {},
	"config/system/services/prometheus/port":           {},
	"config/system/services/snmp":                      {},
	"config/system/services/snmp/enabled":              {},
	"config/system/services/snmp/listen-address":       {},
	"config/system/services/snmp/port":                 {},
	"config/system/services/snmp/community":            {},
	"config/chassis":                                   {},
	"config/chassis/cluster":                           {},
	"config/chassis/cluster/enabled":                   {},
	"config/chassis/cluster/node":                      {},
	"config/chassis/cluster/node/name":                 {},
	"config/chassis/cluster/node/address":              {},
	"config/chassis/cluster/node/priority":             {},
	"config/chassis/cluster/sync":                      {},
	"config/chassis/cluster/sync/etcd":                 {},
	"config/chassis/cluster/sync/etcd/endpoint":        {},

	"config/interfaces":                               {},
	"config/interfaces/interface":                     {},
	"config/interfaces/interface/name":                {},
	"config/interfaces/interface/description":         {},
	"config/interfaces/interface/unit":                {},
	"config/interfaces/interface/unit/name":           {},
	"config/interfaces/interface/unit/family":         {},
	"config/interfaces/interface/unit/family/name":    {},
	"config/interfaces/interface/unit/family/address": {},

	"config/routing":                                  {},
	"config/routing/router-id":                        {},
	"config/routing/autonomous-system":                {},
	"config/routing/static-routes":                    {},
	"config/routing/static-routes/route":              {},
	"config/routing/static-routes/route/prefix":       {},
	"config/routing/static-routes/route/next-hop":     {},
	"config/routing/static-routes/route/distance":     {},
	"config/routing/static-routes/route/bfd":          {},
	"config/routing/static-routes/route/bfd-profile":  {},
	"config/routing/static-routes/route/bfd-source":   {},
	"config/routing/static-routes/route/bfd-multihop": {},

	"config/routing-instances":                              {},
	"config/routing-instances/instance":                     {},
	"config/routing-instances/instance/name":                {},
	"config/routing-instances/instance/instance-type":       {},
	"config/routing-instances/instance/route-distinguisher": {},
	"config/routing-instances/instance/vrf-target":          {},
	"config/routing-instances/instance/vrf-target-import":   {},
	"config/routing-instances/instance/vrf-target-export":   {},
	"config/routing-instances/instance/vrf-import":          {},
	"config/routing-instances/instance/vrf-export":          {},
	"config/routing-instances/instance/interface":           {},

	"config/protocols":                                  {},
	"config/protocols/bfd":                              {},
	"config/protocols/bfd/profile":                      {},
	"config/protocols/bfd/profile/name":                 {},
	"config/protocols/bfd/profile/detect-multiplier":    {},
	"config/protocols/bfd/profile/receive-interval":     {},
	"config/protocols/bfd/profile/transmit-interval":    {},
	"config/protocols/bfd/profile/echo-mode":            {},
	"config/protocols/bfd/profile/passive-mode":         {},
	"config/protocols/bfd/peer":                         {},
	"config/protocols/bfd/peer/address":                 {},
	"config/protocols/bfd/peer/local-address":           {},
	"config/protocols/bfd/peer/interface":               {},
	"config/protocols/bfd/peer/vrf":                     {},
	"config/protocols/bfd/peer/multihop":                {},
	"config/protocols/bfd/peer/profile":                 {},
	"config/protocols/bfd/peer/detect-multiplier":       {},
	"config/protocols/bfd/peer/receive-interval":        {},
	"config/protocols/bfd/peer/transmit-interval":       {},
	"config/protocols/bfd/peer/echo-mode":               {},
	"config/protocols/bfd/peer/passive-mode":            {},
	"config/protocols/bfd/peer/shutdown":                {},
	"config/protocols/bgp":                              {},
	"config/protocols/bgp/rpki-cache":                   {},
	"config/protocols/bgp/flowspec-peer":                {},
	"config/protocols/bgp/flowspec-input":               {},
	"config/protocols/bgp/group":                        {},
	"config/protocols/bgp/group/name":                   {},
	"config/protocols/bgp/group/type":                   {},
	"config/protocols/bgp/group/inet-vpn":               {},
	"config/protocols/bgp/group/inet6-vpn":              {},
	"config/protocols/bgp/group/import":                 {},
	"config/protocols/bgp/group/export":                 {},
	"config/protocols/bgp/group/neighbor":               {},
	"config/protocols/bgp/group/neighbor/ip":            {},
	"config/protocols/bgp/group/neighbor/peer-as":       {},
	"config/protocols/bgp/group/neighbor/description":   {},
	"config/protocols/bgp/group/neighbor/local-address": {},
	"config/protocols/bgp/group/neighbor/bfd":           {},
	"config/protocols/bgp/group/neighbor/bfd-profile":   {},
	"config/protocols/evpn":                             {},
	"config/protocols/evpn/vni":                         {},
	"config/protocols/evpn/vni/id":                      {},
	"config/protocols/evpn/vni/type":                    {},
	"config/protocols/evpn/vni/bridge-domain":           {},
	"config/protocols/evpn/vni/vlan-id":                 {},
	"config/protocols/evpn/vni/inner-vlan-id":           {},
	"config/protocols/evpn/vni/routing-instance":        {},
	"config/protocols/evpn/vni/route-distinguisher":     {},
	"config/protocols/evpn/vni/vrf-target":              {},
	"config/protocols/evpn/vni/vrf-target-import":       {},
	"config/protocols/evpn/vni/vrf-target-export":       {},
	"config/protocols/evpn/vni/source-interface":        {},
	"config/protocols/evpn/vni/source-address":          {},
	"config/protocols/evpn/vni/multicast-group":         {},
	"config/protocols/evpn/vni/remote-vtep":             {},
	"config/protocols/evpn/vni/access-interface":        {},
	"config/protocols/evpn/vni/esi":                     {},
	"config/protocols/evpn/vni/redundancy-mode":         {},
	"config/protocols/evpn/vni/df-preference":           {},
	"config/protocols/evpn/vni/gateway-address":         {},
	"config/protocols/evpn/vni/gateway-address-v6":      {},
	"config/protocols/ospf":                             {},
	"config/protocols/ospf/router-id":                   {},
	"config/protocols/ospf/area":                        {},
	"config/protocols/ospf/area/name":                   {},
	"config/protocols/ospf/area/area-id":                {},
	"config/protocols/ospf/area/interface":              {},
	"config/protocols/ospf/area/interface/name":         {},
	"config/protocols/ospf/area/interface/passive":      {},
	"config/protocols/ospf/area/interface/metric":       {},
	"config/protocols/ospf/area/interface/priority":     {},
	"config/protocols/ospf/area/interface/bfd":          {},
	"config/protocols/ospf/area/interface/bfd-profile":  {},
	"config/protocols/ospf3":                            {},
	"config/protocols/ospf3/router-id":                  {},
	"config/protocols/ospf3/area":                       {},
	"config/protocols/ospf3/area/name":                  {},
	"config/protocols/ospf3/area/area-id":               {},
	"config/protocols/ospf3/area/interface":             {},
	"config/protocols/ospf3/area/interface/name":        {},
	"config/protocols/ospf3/area/interface/passive":     {},
	"config/protocols/ospf3/area/interface/metric":      {},
	"config/protocols/ospf3/area/interface/priority":    {},
	"config/protocols/ospf3/area/interface/bfd":         {},
	"config/protocols/ospf3/area/interface/bfd-profile": {},

	"config/protocols/segment-routing":                       {},
	"config/protocols/segment-routing/locator":               {},
	"config/protocols/segment-routing/local-sid":             {},
	"config/protocols/segment-routing/local-sid/address":     {},
	"config/protocols/segment-routing/local-sid/behavior":    {},
	"config/protocols/segment-routing/local-label":           {},
	"config/protocols/segment-routing/local-label/label":     {},
	"config/protocols/segment-routing/local-label/interface": {},
	"config/protocols/segment-routing/local-label/next-hop":  {},
	"config/protocols/segment-routing/local-label/out-label": {},
	"config/protocols/segment-routing/policy":                {},
	"config/protocols/segment-routing/policy/name":           {},
	"config/protocols/segment-routing/policy/binding-sid":    {},
	"config/protocols/segment-routing/policy/source":         {},
	"config/protocols/segment-routing/policy/segment":        {},
	"config/protocols/segment-routing/steering":              {},
	"config/protocols/segment-routing/steering/prefix":       {},
	"config/protocols/segment-routing/steering/policy":       {},

	"config/protocols/isis":                                 {},
	"config/protocols/isis/net":                             {},
	"config/protocols/isis/interface":                       {},
	"config/protocols/isis/passive-interface":               {},
	"config/protocols/ldp":                                  {},
	"config/protocols/ldp/transport-address":                {},
	"config/protocols/ldp/interface":                        {},
	"config/protocols/mpls":                                 {},
	"config/protocols/mpls/interface":                       {},
	"config/protocols/vrrp":                                 {},
	"config/protocols/vrrp/group":                           {},
	"config/protocols/vrrp/group/name":                      {},
	"config/protocols/vrrp/group/interface":                 {},
	"config/protocols/vrrp/group/virtual-address":           {},
	"config/protocols/vrrp/group/priority":                  {},
	"config/protocols/vrrp/group/preempt":                   {},
	"config/protocols/vrrp/group/advertisement-interval-ms": {},

	"config/class-of-service":                                                                {},
	"config/class-of-service/forwarding-classes":                                             {},
	"config/class-of-service/forwarding-classes/forwarding-class":                            {},
	"config/class-of-service/forwarding-classes/forwarding-class/name":                       {},
	"config/class-of-service/forwarding-classes/forwarding-class/queue":                      {},
	"config/class-of-service/traffic-control-profiles":                                       {},
	"config/class-of-service/traffic-control-profiles/traffic-control-profile":               {},
	"config/class-of-service/traffic-control-profiles/traffic-control-profile/policing-rate": {},
	"config/class-of-service/traffic-control-profiles/traffic-control-profile/burst-size":    {},
	"config/class-of-service/traffic-control-profiles/traffic-control-profile/mark-dscp":     {},
	"config/class-of-service/traffic-control-profiles/traffic-control-profile/name":          {},
	"config/class-of-service/traffic-control-profiles/traffic-control-profile/shaping-rate":  {},
	"config/class-of-service/traffic-control-profiles/traffic-control-profile/scheduler-map": {},
	"config/class-of-service/traffic-control-profiles/traffic-control-profile/priority-dscp": {},
	"config/class-of-service/traffic-control-profiles/traffic-control-profile/priority-rate": {},
	"config/class-of-service/traffic-control-profiles/traffic-control-profile/default-rate":  {},
	"config/class-of-service/interfaces":                                                     {},
	"config/class-of-service/interfaces/interface":                                           {},
	"config/class-of-service/interfaces/interface/name":                                      {},
	"config/class-of-service/interfaces/interface/output-traffic-control-profile":            {},

	"config/security":                     {},
	"config/security/netconf":             {},
	"config/security/netconf/ssh":         {},
	"config/security/netconf/ssh/port":    {},
	"config/security/rate-limit":          {},
	"config/security/rate-limit/per-ip":   {},
	"config/security/rate-limit/per-user": {},
}

var configTextContentPaths = map[string]struct{}{
	"config/system/configuration-database/max-configurations": {},

	"config/protocols/bgp/flowspec-peer":                 {},
	"config/protocols/bgp/flowspec-input":                {},
	"config/protocols/bgp/rpki-cache":                    {},
	"config/interfaces/interface/aggregate":              {},
	"config/interfaces/interface/lacp":                   {},
	"config/interfaces/interface/unit/vlan-id":           {},
	"config/interfaces/interface/unit/family/input":      {},
	"config/interfaces/interface/unit/family/output":     {},
	"config/forwarding-options/nat44/inside-interface":   {},
	"config/forwarding-options/nat44/outside-interface":  {},
	"config/forwarding-options/nat44/pool-address":       {},
	"config/forwarding-options/nat44/session-limit":      {},
	"config/forwarding-options/nat44/udp-timeout":        {},
	"config/forwarding-options/ipfix/interface":          {},
	"config/forwarding-options/nat64/inside-interface":   {},
	"config/forwarding-options/nat64/outside-interface":  {},
	"config/forwarding-options/nat64/pool-address":       {},
	"config/forwarding-options/nat64/udp-timeout":        {},
	"config/forwarding-options/ipfix/observation/name":   {},
	"config/forwarding-options/ipfix/observation/family": {},
	"config/forwarding-options/ipfix/source-address":     {},
	"config/forwarding-options/ipfix/collector-address":  {},
	"config/forwarding-options/ipfix/collector-port":     {},
	"config/firewall/filter/family":                      {},
	"config/firewall/filter/name":                        {},
	"config/firewall/filter/term/name":                   {},
	"config/firewall/filter/term/source-address":         {},
	"config/firewall/filter/term/destination-address":    {},
	"config/firewall/filter/term/protocol":               {},
	"config/firewall/filter/term/source-port":            {},
	"config/firewall/filter/term/destination-port":       {},
	"config/firewall/filter/term/action":                 {},
	"config/system/host-name":                            {},
	"config/system/services/web-ui/enabled":              {},
	"config/system/services/web-ui/listen-address":       {},
	"config/system/services/web-ui/port":                 {},
	"config/system/services/prometheus/enabled":          {},
	"config/system/services/prometheus/listen-address":   {},
	"config/system/services/prometheus/port":             {},
	"config/system/services/snmp/enabled":                {},
	"config/system/services/snmp/listen-address":         {},
	"config/system/services/snmp/port":                   {},
	"config/system/services/snmp/community":              {},
	"config/chassis/cluster/enabled":                     {},
	"config/chassis/cluster/node/name":                   {},
	"config/chassis/cluster/node/address":                {},
	"config/chassis/cluster/node/priority":               {},
	"config/chassis/cluster/sync/etcd/endpoint":          {},

	"config/interfaces/interface/name":                {},
	"config/interfaces/interface/description":         {},
	"config/interfaces/interface/unit/name":           {},
	"config/interfaces/interface/unit/family/name":    {},
	"config/interfaces/interface/unit/family/address": {},

	"config/routing/router-id":                        {},
	"config/routing/autonomous-system":                {},
	"config/routing/static-routes/route/prefix":       {},
	"config/routing/static-routes/route/next-hop":     {},
	"config/routing/static-routes/route/distance":     {},
	"config/routing/static-routes/route/bfd":          {},
	"config/routing/static-routes/route/bfd-profile":  {},
	"config/routing/static-routes/route/bfd-source":   {},
	"config/routing/static-routes/route/bfd-multihop": {},

	"config/routing-instances/instance/name":                {},
	"config/routing-instances/instance/instance-type":       {},
	"config/routing-instances/instance/route-distinguisher": {},
	"config/routing-instances/instance/vrf-target":          {},
	"config/routing-instances/instance/vrf-target-import":   {},
	"config/routing-instances/instance/vrf-target-export":   {},
	"config/routing-instances/instance/vrf-import":          {},
	"config/routing-instances/instance/vrf-export":          {},
	"config/routing-instances/instance/interface":           {},

	"config/protocols/bfd/profile/name":              {},
	"config/protocols/bfd/profile/detect-multiplier": {},
	"config/protocols/bfd/profile/receive-interval":  {},
	"config/protocols/bfd/profile/transmit-interval": {},
	"config/protocols/bfd/profile/echo-mode":         {},
	"config/protocols/bfd/profile/passive-mode":      {},
	"config/protocols/bfd/peer/address":              {},
	"config/protocols/bfd/peer/local-address":        {},
	"config/protocols/bfd/peer/interface":            {},
	"config/protocols/bfd/peer/vrf":                  {},
	"config/protocols/bfd/peer/multihop":             {},
	"config/protocols/bfd/peer/profile":              {},
	"config/protocols/bfd/peer/detect-multiplier":    {},
	"config/protocols/bfd/peer/receive-interval":     {},
	"config/protocols/bfd/peer/transmit-interval":    {},
	"config/protocols/bfd/peer/echo-mode":            {},
	"config/protocols/bfd/peer/passive-mode":         {},
	"config/protocols/bfd/peer/shutdown":             {},

	"config/protocols/bgp/group/name":                   {},
	"config/protocols/bgp/group/type":                   {},
	"config/protocols/bgp/group/inet-vpn":               {},
	"config/protocols/bgp/group/inet6-vpn":              {},
	"config/protocols/bgp/group/import":                 {},
	"config/protocols/bgp/group/export":                 {},
	"config/protocols/bgp/group/neighbor/ip":            {},
	"config/protocols/bgp/group/neighbor/peer-as":       {},
	"config/protocols/bgp/group/neighbor/description":   {},
	"config/protocols/bgp/group/neighbor/local-address": {},
	"config/protocols/bgp/group/neighbor/bfd":           {},
	"config/protocols/bgp/group/neighbor/bfd-profile":   {},

	"config/protocols/evpn/vni/id":                  {},
	"config/protocols/evpn/vni/type":                {},
	"config/protocols/evpn/vni/bridge-domain":       {},
	"config/protocols/evpn/vni/vlan-id":             {},
	"config/protocols/evpn/vni/inner-vlan-id":       {},
	"config/protocols/evpn/vni/routing-instance":    {},
	"config/protocols/evpn/vni/route-distinguisher": {},
	"config/protocols/evpn/vni/vrf-target":          {},
	"config/protocols/evpn/vni/vrf-target-import":   {},
	"config/protocols/evpn/vni/vrf-target-export":   {},
	"config/protocols/evpn/vni/source-interface":    {},
	"config/protocols/evpn/vni/source-address":      {},
	"config/protocols/evpn/vni/multicast-group":     {},
	"config/protocols/evpn/vni/remote-vtep":         {},
	"config/protocols/evpn/vni/access-interface":    {},
	"config/protocols/evpn/vni/esi":                 {},
	"config/protocols/evpn/vni/redundancy-mode":     {},
	"config/protocols/evpn/vni/df-preference":       {},
	"config/protocols/evpn/vni/gateway-address":     {},
	"config/protocols/evpn/vni/gateway-address-v6":  {},

	"config/protocols/ospf/router-id":                   {},
	"config/protocols/ospf/area/name":                   {},
	"config/protocols/ospf/area/area-id":                {},
	"config/protocols/ospf/area/interface/name":         {},
	"config/protocols/ospf/area/interface/passive":      {},
	"config/protocols/ospf/area/interface/metric":       {},
	"config/protocols/ospf/area/interface/priority":     {},
	"config/protocols/ospf/area/interface/bfd":          {},
	"config/protocols/ospf/area/interface/bfd-profile":  {},
	"config/protocols/ospf3/router-id":                  {},
	"config/protocols/ospf3/area/name":                  {},
	"config/protocols/ospf3/area/area-id":               {},
	"config/protocols/ospf3/area/interface/name":        {},
	"config/protocols/ospf3/area/interface/passive":     {},
	"config/protocols/ospf3/area/interface/metric":      {},
	"config/protocols/ospf3/area/interface/priority":    {},
	"config/protocols/ospf3/area/interface/bfd":         {},
	"config/protocols/ospf3/area/interface/bfd-profile": {},

	"config/protocols/segment-routing/locator":               {},
	"config/protocols/segment-routing/local-sid/address":     {},
	"config/protocols/segment-routing/local-sid/behavior":    {},
	"config/protocols/segment-routing/local-label/label":     {},
	"config/protocols/segment-routing/local-label/interface": {},
	"config/protocols/segment-routing/local-label/next-hop":  {},
	"config/protocols/segment-routing/local-label/out-label": {},
	"config/protocols/segment-routing/policy/name":           {},
	"config/protocols/segment-routing/policy/binding-sid":    {},
	"config/protocols/segment-routing/policy/source":         {},
	"config/protocols/segment-routing/policy/segment":        {},
	"config/protocols/segment-routing/steering/prefix":       {},
	"config/protocols/segment-routing/steering/policy":       {},

	"config/protocols/isis/net":                             {},
	"config/protocols/isis/interface":                       {},
	"config/protocols/isis/passive-interface":               {},
	"config/protocols/ldp/transport-address":                {},
	"config/protocols/ldp/interface":                        {},
	"config/protocols/mpls/interface":                       {},
	"config/protocols/vrrp/group/name":                      {},
	"config/protocols/vrrp/group/interface":                 {},
	"config/protocols/vrrp/group/virtual-address":           {},
	"config/protocols/vrrp/group/priority":                  {},
	"config/protocols/vrrp/group/preempt":                   {},
	"config/protocols/vrrp/group/advertisement-interval-ms": {},

	"config/class-of-service/forwarding-classes/forwarding-class/name":                       {},
	"config/class-of-service/forwarding-classes/forwarding-class/queue":                      {},
	"config/class-of-service/traffic-control-profiles/traffic-control-profile/policing-rate": {},
	"config/class-of-service/traffic-control-profiles/traffic-control-profile/burst-size":    {},
	"config/class-of-service/traffic-control-profiles/traffic-control-profile/mark-dscp":     {},
	"config/class-of-service/traffic-control-profiles/traffic-control-profile/name":          {},
	"config/class-of-service/traffic-control-profiles/traffic-control-profile/shaping-rate":  {},
	"config/class-of-service/traffic-control-profiles/traffic-control-profile/scheduler-map": {},
	"config/class-of-service/traffic-control-profiles/traffic-control-profile/priority-dscp": {},
	"config/class-of-service/traffic-control-profiles/traffic-control-profile/priority-rate": {},
	"config/class-of-service/traffic-control-profiles/traffic-control-profile/default-rate":  {},
	"config/class-of-service/interfaces/interface/name":                                      {},
	"config/class-of-service/interfaces/interface/output-traffic-control-profile":            {},

	"config/security/netconf/ssh/port":    {},
	"config/security/rate-limit/per-ip":   {},
	"config/security/rate-limit/per-user": {},
}

func isConfigTextContentPath(path []string) bool {
	_, ok := configTextContentPaths[strings.Join(path, "/")]
	return ok
}

func normalizeConfigXML(xmlData []byte) ([]byte, error) {
	trimmed := bytes.TrimSpace(xmlData)
	if len(trimmed) == 0 {
		return []byte("<config/>"), nil
	}

	decoder := xml.NewDecoder(bytes.NewReader(trimmed))
	decoder.Strict = true
	decoder.Entity = nil
	sawProcInst := false
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return []byte("<config/>"), nil
		}
		if err != nil {
			return nil, NewRPCError(ErrorTypeRPC, ErrorTagMalformedMessage,
				fmt.Sprintf("failed to parse config XML: %v", err)).
				WithPath("/rpc/edit-config/config")
		}
		switch t := token.(type) {
		case xml.ProcInst:
			sawProcInst = true
		case xml.CharData:
			if len(bytes.TrimSpace(t)) > 0 {
				return nil, ErrMalformedMessage("unexpected text in /rpc/edit-config/config").
					WithPath("/rpc/edit-config/config")
			}
		case xml.StartElement:
			if t.Name.Local == "config" {
				return trimmed, nil
			}
			if sawProcInst {
				return nil, NewRPCError(ErrorTypeRPC, ErrorTagMalformedMessage,
					"XML declaration requires a config root element").
					WithPath("/rpc/edit-config/config")
			}
			normalized := make([]byte, 0, len(trimmed)+len("<config></config>"))
			normalized = append(normalized, "<config>"...)
			normalized = append(normalized, trimmed...)
			normalized = append(normalized, "</config>"...)
			return normalized, nil
		}
	}
}

func validateConfigXMLAllowlist(xmlData []byte) error {
	decoder := xml.NewDecoder(bytes.NewReader(xmlData))
	decoder.Strict = true
	decoder.Entity = nil
	stack := []string{}
	elementCount := 0
	rootSeen := false

	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return NewRPCError(ErrorTypeRPC, ErrorTagMalformedMessage,
				fmt.Sprintf("invalid XML: %v", err)).
				WithPath("/rpc/edit-config/config")
		}

		switch t := token.(type) {
		case xml.StartElement:
			if len(stack) == 0 {
				if rootSeen {
					return NewRPCError(ErrorTypeRPC, ErrorTagMalformedMessage,
						"trailing content after config element").
						WithPath("/rpc/edit-config/config")
				}
				rootSeen = true
			}
			elementCount++
			if elementCount > MaxXMLElements {
				return NewRPCError(ErrorTypeProtocol, ErrorTagInvalidValue,
					fmt.Sprintf("config XML exceeds maximum element limit (%d)", MaxXMLElements)).
					WithPath("/rpc/edit-config/config").
					WithAppTag("size-limit")
			}
			path := append(append([]string{}, stack...), t.Name.Local)
			if err := validateConfigElement(t.Name, path); err != nil {
				return err
			}
			if err := validateConfigAttributes(t, path); err != nil {
				return err
			}
			stack = append(stack, t.Name.Local)
		case xml.EndElement:
			if len(stack) == 0 {
				return NewRPCError(ErrorTypeRPC, ErrorTagMalformedMessage,
					fmt.Sprintf("unexpected closing element: %s", t.Name.Local)).
					WithPath("/rpc/edit-config/config")
			}
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if err := validateConfigTextContent(stack, t); err != nil {
				return err
			}
		}
	}
}

func validateConfigTextContent(path []string, text xml.CharData) error {
	if len(bytes.TrimSpace(text)) == 0 {
		return nil
	}
	if isConfigTextContentPath(path) {
		return nil
	}
	return ErrMalformedMessage(fmt.Sprintf("unexpected text in %s", configElementRPCPath(path))).
		WithPath(configElementRPCPath(path))
}

func validateConfigAttributes(start xml.StartElement, path []string) error {
	if len(start.Attr) > MaxXMLAttributes {
		return NewRPCError(ErrorTypeProtocol, ErrorTagInvalidValue,
			fmt.Sprintf("config element %s exceeds maximum attribute limit (%d)", start.Name.Local, MaxXMLAttributes)).
			WithPath(configElementRPCPath(path)).
			WithAppTag("attribute-limit")
	}
	for _, attr := range start.Attr {
		if isNamespaceDeclarationAttribute(attr) {
			if !isAllowedConfigNamespaceDeclaration(attr.Value) {
				return NewRPCError(ErrorTypeProtocol, ErrorTagUnknownNamespace,
					fmt.Sprintf("invalid namespace declaration for config element %s", start.Name.Local)).
					WithPath(configElementRPCPath(path)).
					WithBadNamespace(attr.Value)
			}
			continue
		}
		if attr.Name.Local == "operation" && (attr.Name.Space == "" || attr.Name.Space == NetconfBaseNS) {
			return NewRPCError(ErrorTypeProtocol, ErrorTagOperationNotSupported,
				"per-element operation attributes are not supported").
				WithPath(configElementRPCPath(path)).
				WithBadAttribute(attr.Name.Local)
		}
		err := ErrUnknownAttribute(configElementRPCPath(path), attr.Name.Local)
		if attr.Name.Space != "" {
			err = err.WithBadNamespace(attr.Name.Space)
		}
		return err
	}
	return nil
}

func isNamespaceDeclarationAttribute(attr xml.Attr) bool {
	_, ok := namespaceDeclarationAttrName(attr)
	return ok
}

func isAllowedConfigNamespaceDeclaration(namespace string) bool {
	return namespace == "" ||
		namespace == NetconfBaseNS ||
		namespace == ArcaConfigNS ||
		namespace == IETFInterfacesNS ||
		namespace == IETFRoutingNS
}

func validateConfigElement(name xml.Name, path []string) error {
	key := strings.Join(path, "/")
	if _, ok := allowedConfigElementPaths[key]; !ok {
		return ErrUnsupportedConfigElement(name.Local)
	}
	if !isAllowedConfigNamespace(path, name.Space) {
		return NewRPCError(ErrorTypeProtocol, ErrorTagUnknownNamespace,
			fmt.Sprintf("invalid namespace for config element %s", name.Local)).
			WithPath(configElementRPCPath(path)).
			WithBadNamespace(name.Space)
	}
	return nil
}

func isAllowedConfigNamespace(path []string, namespace string) bool {
	if namespace == "" || namespace == NetconfBaseNS {
		return true
	}
	if len(path) == 1 {
		return namespace == ArcaConfigNS || namespace == IETFInterfacesNS || namespace == IETFRoutingNS
	}
	switch path[1] {
	case "system", "chassis", "protocols", "routing-instances", "class-of-service", "security", "firewall", "forwarding-options":
		return namespace == ArcaConfigNS
	case "interfaces":
		return namespace == IETFInterfacesNS
	case "routing":
		return namespace == IETFRoutingNS
	default:
		return false
	}
}

func configElementRPCPath(path []string) string {
	if len(path) <= 1 {
		return "/rpc/edit-config/config"
	}
	return "/rpc/edit-config/config/" + strings.Join(path[1:], "/")
}

// ApplyConfigEdit applies edit-config changes to existing config based on default-operation.
func ApplyConfigEdit(existing, edit *config.Config, defaultOp DefaultOperation) (*config.Config, error) {
	if existing == nil {
		return edit, nil
	}

	if edit == nil {
		return existing, nil
	}

	// Create a copy of existing to avoid mutating original
	merged := *existing
	merged.IPFIX = existing.IPFIX.Clone()
	merged.NAT44 = existing.NAT44.Clone()
	merged.NAT64 = existing.NAT64.Clone()
	if existing.Protocols != nil && edit.Protocols != nil && (edit.Protocols.BGP != nil || edit.Protocols.VRRP != nil) {
		protocols := *existing.Protocols
		if protocols.VRRP != nil && edit.Protocols.VRRP != nil {
			vrrp := *protocols.VRRP
			vrrp.Groups = maps.Clone(vrrp.Groups)
			protocols.VRRP = &vrrp
		}
		if protocols.BGP != nil && edit.Protocols.BGP != nil {
			bgp := *protocols.BGP
			bgp.Groups = maps.Clone(bgp.Groups)
			protocols.BGP = &bgp
		}
		merged.Protocols = &protocols
	}
	if cos := existing.ClassOfService; cos != nil && edit.ClassOfService != nil {
		copy := *cos
		copy.ForwardingClasses = maps.Clone(cos.ForwardingClasses)
		copy.TrafficControlProfiles = maps.Clone(cos.TrafficControlProfiles)
		copy.Interfaces = maps.Clone(cos.Interfaces)
		merged.ClassOfService = &copy
	}
	if merged.Interfaces == nil {
		merged.Interfaces = make(map[string]*config.Interface)
	}

	// Apply default operation
	switch defaultOp {
	case DefaultOpMerge:
		// Merge: Add or update elements
		return mergeConfigs(&merged, edit)

	case DefaultOpReplace:
		// Replace: Replace entire subtrees
		return replaceConfigs(&merged, edit)

	case DefaultOpNone:
		// None: only explicit per-element operations apply. They are rejected
		// during XML parsing, so implicit edit payloads leave the config unchanged.
		return &merged, nil

	default:
		return nil, NewRPCError(ErrorTypeProtocol, ErrorTagOperationNotSupported,
			fmt.Sprintf("unsupported default-operation: %s", defaultOp)).
			WithPath("/rpc/edit-config/default-operation").
			WithBadElement(string(defaultOp))
	}
}

// mergeConfigs merges edit into existing
func mergeConfigs(existing, edit *config.Config) (*config.Config, error) {
	if n := edit.NAT64; n != nil {
		if existing.NAT64 == nil {
			existing.NAT64 = &config.NAT64{}
		}
		dst := existing.NAT64
		if n.Inside != "" {
			dst.Inside = n.Inside
		}
		if n.Outside != "" {
			dst.Outside = n.Outside
		}
		if n.UDPTimeout != 0 {
			dst.UDPTimeout = n.UDPTimeout
		}
		for _, addr := range n.Pool {
			if !slices.Contains(dst.Pool, addr) {
				dst.Pool = append(dst.Pool, addr)
			}
		}
	}
	if n := edit.NAT44; n != nil {
		if existing.NAT44 == nil {
			existing.NAT44 = &config.NAT44{}
		}
		dst := existing.NAT44
		if n.Inside != "" {
			dst.Inside = n.Inside
		}
		if n.Outside != "" {
			dst.Outside = n.Outside
		}
		if n.Sessions != 0 {
			dst.Sessions = n.Sessions
		}
		if n.UDPTimeout != 0 {
			dst.UDPTimeout = n.UDPTimeout
		}
		for _, addr := range n.Pool {
			if !slices.Contains(dst.Pool, addr) {
				dst.Pool = append(dst.Pool, addr)
			}
		}
	}
	if f := edit.IPFIX; f != nil {
		if existing.IPFIX == nil {
			existing.IPFIX = &config.IPFIX{Port: 4739}
		}
		if f.Source != "" {
			existing.IPFIX.Source = f.Source
		}
		if f.Collector != "" {
			existing.IPFIX.Collector = f.Collector
		}
		if existing.IPFIX.Interfaces == nil {
			existing.IPFIX.Interfaces = map[string]string{}
		}
		maps.Copy(existing.IPFIX.Interfaces, f.Interfaces)
		if f.Port != 0 {
			existing.IPFIX.Port = f.Port
		}
	}
	for key, terms := range edit.Firewall {
		if existing.Firewall == nil {
			existing.Firewall = make(config.Firewall)
		}
		existing.Firewall[key] = terms
	}
	// Merge system
	if edit.System != nil {
		if existing.System == nil {
			existing.System = &config.SystemConfig{}
		}
		if edit.System.HostName != "" {
			existing.System.HostName = edit.System.HostName
		}
		if edit.System.ConfigurationDatabase != nil {
			existing.System.ConfigurationDatabase = edit.System.ConfigurationDatabase.Clone()
		}
		if edit.System.Services != nil {
			mergeSystemServices(existing.System, edit.System.Services)
		}
	}

	// Merge chassis
	if edit.Chassis != nil {
		existing.Chassis = edit.Chassis
	}

	// Merge interfaces
	if edit.Interfaces != nil {
		if existing.Interfaces == nil {
			existing.Interfaces = make(map[string]*config.Interface)
		}
		for name, editIface := range edit.Interfaces {
			if existing.Interfaces[name] == nil {
				existing.Interfaces[name] = &config.Interface{
					Units: make(map[int]*config.Unit),
				}
			}
			existingIface := existing.Interfaces[name]
			if editIface.Aggregate != "" {
				existingIface.Aggregate = editIface.Aggregate
			}
			if editIface.LACP {
				existingIface.LACP = true
				existingIface.LACPPassive = editIface.LACPPassive
			}

			if editIface.Description != "" {
				existingIface.Description = editIface.Description
			}

			// Merge units
			if editIface.Units != nil {
				if existingIface.Units == nil {
					existingIface.Units = make(map[int]*config.Unit)
				}
				for unitNum, editUnit := range editIface.Units {
					if existingIface.Units[unitNum] == nil {
						existingIface.Units[unitNum] = &config.Unit{
							Family: make(map[string]*config.Family),
						}
					}
					existingUnit := existingIface.Units[unitNum]
					if editUnit.VLANID != 0 {
						existingUnit.VLANID = editUnit.VLANID
					}

					// Merge families
					if editUnit.Family != nil {
						if existingUnit.Family == nil {
							existingUnit.Family = make(map[string]*config.Family)
						}
						for familyName, editFamily := range editUnit.Family {
							if existingUnit.Family[familyName] == nil {
								existingUnit.Family[familyName] = &config.Family{
									Addresses: make([]string, 0),
								}
							}
							existingFamily := existingUnit.Family[familyName]
							if editFamily.Input != "" {
								existingFamily.Input = editFamily.Input
							}
							if editFamily.Output != "" {
								existingFamily.Output = editFamily.Output
							}

							// Merge addresses (append unique)
							for _, addr := range editFamily.Addresses {
								if !contains(existingFamily.Addresses, addr) {
									existingFamily.Addresses = append(existingFamily.Addresses, addr)
								}
							}
						}
					}
				}
			}
		}
	}

	// Merge routing options
	if edit.RoutingOptions != nil {
		if existing.RoutingOptions == nil {
			existing.RoutingOptions = &config.RoutingOptions{}
		}
		if edit.RoutingOptions.RouterID != "" {
			existing.RoutingOptions.RouterID = edit.RoutingOptions.RouterID
		}
		if edit.RoutingOptions.AutonomousSystem != 0 {
			existing.RoutingOptions.AutonomousSystem = edit.RoutingOptions.AutonomousSystem
		}
		if len(edit.RoutingOptions.StaticRoutes) > 0 {
			// Merge static routes
			existing.RoutingOptions.StaticRoutes = append(
				existing.RoutingOptions.StaticRoutes,
				edit.RoutingOptions.StaticRoutes...)
		}
	}

	// Merge routing instances
	if edit.RoutingInstances != nil {
		if existing.RoutingInstances == nil {
			existing.RoutingInstances = make(map[string]*config.RoutingInstance)
		}
		for name, instance := range edit.RoutingInstances {
			existing.RoutingInstances[name] = instance
		}
	}

	// Merge protocols
	if edit.Protocols != nil {
		if existing.Protocols == nil {
			existing.Protocols = &config.ProtocolConfig{}
		}

		if edit.Protocols.BFD != nil {
			if existing.Protocols.BFD == nil {
				existing.Protocols.BFD = &config.BFDConfig{
					Profiles: make(map[string]*config.BFDProfile),
					Peers:    make(map[string]*config.BFDPeer),
				}
			}
			if existing.Protocols.BFD.Profiles == nil {
				existing.Protocols.BFD.Profiles = make(map[string]*config.BFDProfile)
			}
			if existing.Protocols.BFD.Peers == nil {
				existing.Protocols.BFD.Peers = make(map[string]*config.BFDPeer)
			}
			for name, profile := range edit.Protocols.BFD.Profiles {
				existing.Protocols.BFD.Profiles[name] = profile
			}
			for address, peer := range edit.Protocols.BFD.Peers {
				existing.Protocols.BFD.Peers[address] = peer
			}
		}

		// Merge BGP
		if edit.Protocols.BGP != nil {
			if existing.Protocols.BGP == nil {
				existing.Protocols.BGP = &config.BGPConfig{
					Groups: make(map[string]*config.BGPGroup),
				}
			}
			if edit.Protocols.BGP.FlowPeer != "" {
				existing.Protocols.BGP.FlowPeer = edit.Protocols.BGP.FlowPeer
			}
			if edit.Protocols.BGP.FlowInput != "" {
				existing.Protocols.BGP.FlowInput = edit.Protocols.BGP.FlowInput
			}
			if edit.Protocols.BGP.RPKICache != "" {
				existing.Protocols.BGP.RPKICache = edit.Protocols.BGP.RPKICache
			}
			if existing.Protocols.BGP.Groups == nil {
				existing.Protocols.BGP.Groups = make(map[string]*config.BGPGroup)
			}
			for groupName, editGroup := range edit.Protocols.BGP.Groups {
				existing.Protocols.BGP.Groups[groupName] = editGroup
			}
		}

		if edit.Protocols.EVPN != nil {
			if existing.Protocols.EVPN == nil {
				existing.Protocols.EVPN = &config.EVPNConfig{
					VNIs: make(map[int]*config.EVPNVNI),
				}
			}
			if existing.Protocols.EVPN.VNIs == nil {
				existing.Protocols.EVPN.VNIs = make(map[int]*config.EVPNVNI)
			}
			for vni, entry := range edit.Protocols.EVPN.VNIs {
				existing.Protocols.EVPN.VNIs[vni] = entry
			}
		}

		// Merge OSPF
		if edit.Protocols.OSPF != nil {
			mergeOSPFConfig(&existing.Protocols.OSPF, edit.Protocols.OSPF)
		}
		if edit.Protocols.OSPF3 != nil {
			mergeOSPFConfig(&existing.Protocols.OSPF3, edit.Protocols.OSPF3)
		}

		if s := edit.Protocols.SegmentRouting.Clone(); s != nil {
			if existing.Protocols.SegmentRouting == nil {
				existing.Protocols.SegmentRouting = &config.SegmentRoutingConfig{}
			}
			dst := existing.Protocols.SegmentRouting
			if s.Locator != "" {
				dst.Locator = s.Locator
			}
			dst.LocalSIDs = mergeSegments(dst.LocalSIDs, s.LocalSIDs, func(v config.LocalSID) string { return v.Address })
			dst.Labels = mergeSegments(dst.Labels, s.Labels, func(v config.SegmentLabel) uint32 { return v.Label })
			dst.Policies = mergeSegments(dst.Policies, s.Policies, func(v config.SegmentPolicy) string { return v.Name })
			dst.Steering = mergeSegments(dst.Steering, s.Steering, func(v config.SegmentSteering) string { return v.Prefix })
		}
		if i := edit.Protocols.ISIS; i != nil {
			if existing.Protocols.ISIS == nil {
				existing.Protocols.ISIS = &config.ISISConfig{}
			}
			dst := existing.Protocols.ISIS
			if i.NET != "" {
				dst.NET = i.NET
			}
			dst.Interfaces = mergeCoreLinks(dst.Interfaces, i.Interfaces)
			dst.Passive = mergeCoreLinks(dst.Passive, i.Passive)
		}
		if l := edit.Protocols.LDP; l != nil {
			if existing.Protocols.LDP == nil {
				existing.Protocols.LDP = &config.LDPConfig{}
			}
			dst := existing.Protocols.LDP
			if l.Transport != "" {
				dst.Transport = l.Transport
			}
			dst.Interfaces = mergeCoreLinks(dst.Interfaces, l.Interfaces)
		}
		if edit.Protocols.MPLS != nil {
			if existing.Protocols.MPLS == nil {
				existing.Protocols.MPLS = &config.MPLSConfig{}
			}
			for _, iface := range edit.Protocols.MPLS.Interfaces {
				if !contains(existing.Protocols.MPLS.Interfaces, iface) {
					existing.Protocols.MPLS.Interfaces = append(existing.Protocols.MPLS.Interfaces, iface)
				}
			}
		}

		if edit.Protocols.VRRP != nil {
			if existing.Protocols.VRRP == nil {
				existing.Protocols.VRRP = &config.VRRPConfig{
					Groups: make(map[string]*config.VRRPGroup),
				}
			}
			if existing.Protocols.VRRP.Groups == nil {
				existing.Protocols.VRRP.Groups = make(map[string]*config.VRRPGroup)
			}
			for name, group := range edit.Protocols.VRRP.Groups {
				if group == nil {
					continue
				}
				next := *group
				if old := existing.Protocols.VRRP.Groups[name]; old != nil {
					if next.Interface == "" {
						next.Interface = old.Interface
					}
					if next.VirtualAddress == "" {
						next.VirtualAddress = old.VirtualAddress
					}
					if next.Priority == 0 {
						next.Priority = old.Priority
					}
					if next.AdvertisementIntervalMS == 0 {
						next.AdvertisementIntervalMS = old.AdvertisementIntervalMS
					}
					if !next.PreemptSet && !next.Preempt {
						next.Preempt = old.Preempt
					}
				}
				existing.Protocols.VRRP.Groups[name] = &next
			}
		}
	}

	// Merge class of service
	if edit.ClassOfService != nil {
		if existing.ClassOfService == nil {
			existing.ClassOfService = &config.ClassOfServiceConfig{}
		}
		if len(edit.ClassOfService.ForwardingClasses) > 0 {
			if existing.ClassOfService.ForwardingClasses == nil {
				existing.ClassOfService.ForwardingClasses = make(map[string]*config.ForwardingClass)
			}
			for name, fc := range edit.ClassOfService.ForwardingClasses {
				existing.ClassOfService.ForwardingClasses[name] = fc
			}
		}
		if len(edit.ClassOfService.TrafficControlProfiles) > 0 {
			if existing.ClassOfService.TrafficControlProfiles == nil {
				existing.ClassOfService.TrafficControlProfiles = make(map[string]*config.TrafficControlProfile)
			}
			for name, profile := range edit.ClassOfService.TrafficControlProfiles {
				if old := existing.ClassOfService.TrafficControlProfiles[name]; old != nil && profile != nil {
					merged := *old
					if profile.SchedulerMap != "" {
						merged.SchedulerMap = profile.SchedulerMap
					}
					if profile.ShapingRate != 0 {
						merged.ShapingRate = profile.ShapingRate
					}
					if profile.PriorityDSCP != "" {
						merged.PriorityDSCP = profile.PriorityDSCP
					}
					if profile.PriorityRate != 0 {
						merged.PriorityRate = profile.PriorityRate
					}
					if profile.DefaultRate != 0 {
						merged.DefaultRate = profile.DefaultRate
					}
					if profile.PolicingRate != 0 {
						merged.PolicingRate = profile.PolicingRate
					}
					if profile.BurstSize != 0 {
						merged.BurstSize = profile.BurstSize
					}
					if profile.MarkDSCP != "" {
						merged.MarkDSCP = profile.MarkDSCP
					}
					profile = &merged
				}
				existing.ClassOfService.TrafficControlProfiles[name] = profile
			}
		}
		if len(edit.ClassOfService.Interfaces) > 0 {
			if existing.ClassOfService.Interfaces == nil {
				existing.ClassOfService.Interfaces = make(map[string]*config.CoSInterface)
			}
			for name, iface := range edit.ClassOfService.Interfaces {
				existing.ClassOfService.Interfaces[name] = iface
			}
		}
	}

	// Merge security
	if edit.Security != nil {
		if existing.Security == nil {
			existing.Security = &config.SecurityConfig{}
		}
		if edit.Security.NETCONF != nil {
			existing.Security.NETCONF = edit.Security.NETCONF
		}
		if edit.Security.RateLimit != nil {
			existing.Security.RateLimit = edit.Security.RateLimit
		}
	}

	return existing, nil
}

// A keyed path is atomic: never concatenate the new segment list to the old path.
func mergeSegments[T any, K comparable](dst, edits []T, key func(T) K) []T {
	index := make(map[K]int, len(dst))
	for i, item := range dst {
		index[key(item)] = i
	}
	for _, item := range edits {
		if i, ok := index[key(item)]; ok {
			dst[i] = item
			delete(index, key(item))
		} else {
			dst = append(dst, item)
		}
	}
	return dst
}

func mergeCoreLinks(dst, src []string) []string {
	for _, name := range src {
		if !slices.Contains(dst, name) {
			dst = append(dst, name)
		}
	}
	return dst
}

func mergeSystemServices(system *config.SystemConfig, editServices *config.SystemServicesConfig) {
	if system.Services == nil {
		system.Services = &config.SystemServicesConfig{}
	}
	if editServices.WebUI != nil {
		system.Services.WebUI = editServices.WebUI
	}
	if editServices.Prometheus != nil {
		system.Services.Prometheus = editServices.Prometheus
	}
	if editServices.SNMP != nil {
		system.Services.SNMP = editServices.SNMP
	}
}

func mergeOSPFConfig(existing **config.OSPFConfig, edit *config.OSPFConfig) {
	if edit == nil {
		return
	}
	if *existing == nil {
		*existing = &config.OSPFConfig{
			Areas: make(map[string]*config.OSPFArea),
		}
	}
	if edit.RouterID != "" {
		(*existing).RouterID = edit.RouterID
	}
	if (*existing).Areas == nil {
		(*existing).Areas = make(map[string]*config.OSPFArea)
	}
	for areaName, editArea := range edit.Areas {
		(*existing).Areas[areaName] = editArea
	}
}

// replaceConfigs replaces existing config subtrees with edit
func replaceConfigs(existing, edit *config.Config) (*config.Config, error) {
	// Replace entire subtrees
	if edit.System != nil {
		existing.System = edit.System
	}
	if edit.Interfaces != nil {
		existing.Interfaces = edit.Interfaces
	}
	if edit.Chassis != nil {
		existing.Chassis = edit.Chassis
	}
	if edit.RoutingOptions != nil {
		existing.RoutingOptions = edit.RoutingOptions
	}
	if edit.RoutingInstances != nil {
		existing.RoutingInstances = edit.RoutingInstances
	}
	if edit.Protocols != nil {
		existing.Protocols = edit.Protocols
	}
	if edit.ClassOfService != nil {
		existing.ClassOfService = edit.ClassOfService
	}
	if edit.NAT64 != nil {
		existing.NAT64 = edit.NAT64.Clone()
	}
	if edit.NAT44 != nil {
		existing.NAT44 = edit.NAT44.Clone()
	}
	if edit.IPFIX != nil {
		existing.IPFIX = edit.IPFIX.Clone()
		if existing.IPFIX.Port == 0 {
			existing.IPFIX.Port = 4739
		}
	}
	if edit.Security != nil {
		existing.Security = edit.Security
	}
	return existing, nil
}

// contains checks if slice contains string
func contains(slice []string, item string) bool {
	for _, s := range slice {
		if s == item {
			return true
		}
	}
	return false
}

// ValidateConfig performs depth and size validation per Phase 2 Step 3
func ValidateConfig(cfg *config.Config) error {
	if cfg == nil {
		return NewRPCError(ErrorTypeApplication, ErrorTagInvalidValue, "config is nil").
			WithPath("/rpc/edit-config/config")
	}

	// Calculate depth
	depth := calculateConfigDepth(cfg)
	if depth > MaxXMLDepth {
		return NewRPCError(ErrorTypeProtocol, ErrorTagInvalidValue,
			fmt.Sprintf("config exceeds maximum depth limit (%d)", MaxXMLDepth)).
			WithPath("/rpc/edit-config/config").
			WithAppTag("depth-limit")
	}

	// Count elements
	count := countConfigElements(cfg)
	if count > MaxXMLElements {
		return NewRPCError(ErrorTypeProtocol, ErrorTagInvalidValue,
			fmt.Sprintf("config exceeds maximum element limit (%d)", MaxXMLElements)).
			WithPath("/rpc/edit-config/config").
			WithAppTag("size-limit")
	}

	return nil
}

// calculateConfigDepth calculates maximum nesting depth of config
func calculateConfigDepth(cfg *config.Config) int {
	maxDepth := 0

	// System: depth 2 (config > system > hostname)
	if cfg.System != nil {
		maxDepth = max(maxDepth, 2)
		if cfg.System.ConfigurationDatabase != nil {
			maxDepth = max(maxDepth, 3)
		}
		if cfg.System.Services != nil {
			maxDepth = max(maxDepth, 4)
		}
	}

	// Chassis: depth 5 (config > chassis > cluster > sync > etcd > endpoint)
	if cfg.Chassis != nil && cfg.Chassis.Cluster != nil {
		maxDepth = max(maxDepth, 5)
	}

	// Interfaces: depth 5 (config > interfaces > interface > unit > family > address)
	if cfg.Interfaces != nil {
		for _, iface := range cfg.Interfaces {
			if iface.Units != nil {
				maxDepth = max(maxDepth, 5)
				break
			}
		}
	}

	// Routing options: depth 4 (config > routing > static-routes > route)
	if cfg.RoutingOptions != nil && len(cfg.RoutingOptions.StaticRoutes) > 0 {
		maxDepth = max(maxDepth, 4)
	}

	if len(cfg.RoutingInstances) > 0 {
		maxDepth = max(maxDepth, 3)
	}

	// Protocols: depth 5 (config > protocols > bgp > group > neighbor)
	if cfg.Protocols != nil {
		if cfg.Protocols.BFD != nil && (len(cfg.Protocols.BFD.Profiles) > 0 || len(cfg.Protocols.BFD.Peers) > 0) {
			maxDepth = max(maxDepth, 4)
		}
		if cfg.Protocols.BGP != nil && len(cfg.Protocols.BGP.Groups) > 0 {
			maxDepth = max(maxDepth, 5)
		}
		if cfg.Protocols.EVPN != nil && len(cfg.Protocols.EVPN.VNIs) > 0 {
			maxDepth = max(maxDepth, 4)
		}
		if cfg.Protocols.OSPF != nil && len(cfg.Protocols.OSPF.Areas) > 0 {
			maxDepth = max(maxDepth, 5)
		}
		if cfg.Protocols.OSPF3 != nil && len(cfg.Protocols.OSPF3.Areas) > 0 {
			maxDepth = max(maxDepth, 5)
		}
		if cfg.Protocols.SegmentRouting != nil {
			maxDepth = max(maxDepth, 4)
		}
		if cfg.Protocols.ISIS != nil || cfg.Protocols.LDP != nil {
			maxDepth = max(maxDepth, 3)
		}
		if cfg.Protocols.MPLS != nil && len(cfg.Protocols.MPLS.Interfaces) > 0 {
			maxDepth = max(maxDepth, 3)
		}
		if cfg.Protocols.VRRP != nil && len(cfg.Protocols.VRRP.Groups) > 0 {
			maxDepth = max(maxDepth, 4)
		}
	}

	if cfg.NAT44 != nil || cfg.NAT64 != nil {
		maxDepth = max(maxDepth, 3)
	}
	if cfg.IPFIX != nil {
		maxDepth = max(maxDepth, 3)
		for _, mode := range cfg.IPFIX.Interfaces {
			if mode != "inet" {
				maxDepth = max(maxDepth, 4)
			}
		}
	}
	if cfg.ClassOfService != nil {
		maxDepth = max(maxDepth, 4)
	}

	if cfg.Security != nil {
		maxDepth = max(maxDepth, 4)
	}

	return maxDepth
}

// countConfigElements counts total XML elements in config
func countConfigElements(cfg *config.Config) int {
	count := 1 // root <config>

	if cfg.System != nil {
		count += 2 // <system> + <hostname>
		if cfg.System.ConfigurationDatabase != nil {
			count += 2
		}
		if cfg.System.Services != nil {
			count++ // <services>
			if service := cfg.System.Services.WebUI; service != nil {
				count += serviceElementCount(service.Enabled, service.ListenAddress, service.Port, "")
			}
			if service := cfg.System.Services.Prometheus; service != nil {
				count += serviceElementCount(service.Enabled, service.ListenAddress, service.Port, "")
			}
			if service := cfg.System.Services.SNMP; service != nil {
				count += serviceElementCount(service.Enabled, service.ListenAddress, service.Port, service.Community)
			}
		}
	}

	if cfg.Chassis != nil && cfg.Chassis.Cluster != nil {
		count += 2 // <chassis> + <cluster>
		if cfg.Chassis.Cluster.Enabled {
			count++
		}
		for _, node := range cfg.Chassis.Cluster.Nodes {
			if node == nil {
				continue
			}
			count += 2 // <node> + <name>
			if node.Address != "" {
				count++
			}
			if node.Priority != 0 {
				count++
			}
		}
		if cfg.Chassis.Cluster.Sync != nil && cfg.Chassis.Cluster.Sync.Etcd != nil && len(cfg.Chassis.Cluster.Sync.Etcd.Endpoints) > 0 {
			count += 2 // <sync> + <etcd>
			count += len(cfg.Chassis.Cluster.Sync.Etcd.Endpoints)
		}
	}

	if cfg.Interfaces != nil {
		count++ // <interfaces>
		for _, iface := range cfg.Interfaces {
			count += 2 // <interface> + <name>
			if iface.Description != "" {
				count++ // <description>
			}
			if iface.Units != nil {
				for _, unit := range iface.Units {
					count += 2 // <unit> + <name>
					if unit.Family != nil {
						for _, family := range unit.Family {
							count += 2                     // <family> + <name>
							count += len(family.Addresses) // <address> elements
						}
					}
				}
			}
		}
	}

	if cfg.RoutingOptions != nil {
		count++ // <routing>
		if cfg.RoutingOptions.RouterID != "" {
			count++ // <router-id>
		}
		if cfg.RoutingOptions.AutonomousSystem != 0 {
			count++ // <autonomous-system>
		}
		if len(cfg.RoutingOptions.StaticRoutes) > 0 {
			count++ // <static-routes>
			for _, route := range cfg.RoutingOptions.StaticRoutes {
				count += 3 // <route> + <prefix> + <next-hop>
				if route.Distance > 0 {
					count++ // <distance>
				}
				if route.BFD || route.BFDProfile != "" || route.BFDSource != "" || route.BFDMultihop {
					count++ // <bfd>
				}
				if route.BFDProfile != "" {
					count++ // <bfd-profile>
				}
				if route.BFDSource != "" {
					count++ // <bfd-source>
				}
				if route.BFDMultihop {
					count++ // <bfd-multihop>
				}
			}
		}
	}

	if len(cfg.RoutingInstances) > 0 {
		count++ // <routing-instances>
		for _, instance := range cfg.RoutingInstances {
			if instance == nil {
				continue
			}
			count += 2 // <instance> + <name>
			if instance.InstanceType != "" {
				count++
			}
			if instance.RouteDistinguisher != "" {
				count++
			}
			if instance.VRFTarget != "" {
				count++
			}
			count += len(instance.VRFTargetImport)
			count += len(instance.VRFTargetExport)
			count += len(instance.VRFImport)
			count += len(instance.VRFExport)
			count += len(instance.Interfaces)
		}
	}

	if cfg.Protocols != nil {
		count++ // <protocols>
		if cfg.Protocols.BFD != nil {
			count++ // <bfd>
			for _, profile := range cfg.Protocols.BFD.Profiles {
				if profile == nil {
					continue
				}
				count += 2 // <profile> + <name>
				if profile.DetectMultiplier != 0 {
					count++
				}
				if profile.ReceiveInterval != 0 {
					count++
				}
				if profile.TransmitInterval != 0 {
					count++
				}
				if profile.EchoMode {
					count++
				}
				if profile.PassiveMode {
					count++
				}
			}
			for _, peer := range cfg.Protocols.BFD.Peers {
				if peer == nil {
					continue
				}
				count += 2 // <peer> + <address>
				if peer.LocalAddress != "" {
					count++
				}
				if peer.Interface != "" {
					count++
				}
				if peer.VRF != "" {
					count++
				}
				if peer.Multihop {
					count++
				}
				if peer.Profile != "" {
					count++
				}
				if peer.DetectMultiplier != 0 {
					count++
				}
				if peer.ReceiveInterval != 0 {
					count++
				}
				if peer.TransmitInterval != 0 {
					count++
				}
				if peer.EchoMode {
					count++
				}
				if peer.PassiveMode {
					count++
				}
				if peer.Shutdown {
					count++
				}
			}
		}
		if cfg.Protocols.BGP != nil {
			count++ // <bgp>
			if cfg.Protocols.BGP.FlowPeer != "" {
				count++
			}
			if cfg.Protocols.BGP.FlowInput != "" {
				count++
			}
			if cfg.Protocols.BGP.RPKICache != "" {
				count++
			}
			for _, group := range cfg.Protocols.BGP.Groups {
				count += 2 // <group> + <name>
				if group.VPNv4 {
					count++
				}
				if group.VPNv6 {
					count++
				}
				if group.Type != "" {
					count++
				}
				if group.Import != "" {
					count++
				}
				if group.Export != "" {
					count++
				}
				for _, neighbor := range group.Neighbors {
					count += 3 // <neighbor> + <ip> + <peer-as>
					if neighbor.Description != "" {
						count++
					}
					if neighbor.LocalAddress != "" {
						count++
					}
					if neighbor.BFD || neighbor.BFDProfile != "" {
						count++
					}
					if neighbor.BFDProfile != "" {
						count++
					}
				}
			}
		}
		if cfg.Protocols.EVPN != nil && len(cfg.Protocols.EVPN.VNIs) > 0 {
			count++ // <evpn>
			for _, vni := range cfg.Protocols.EVPN.VNIs {
				if vni == nil {
					continue
				}
				count += 2 // <vni> + <id>
				if vni.Type != "" {
					count++
				}
				if vni.BridgeDomain != "" {
					count++
				}
				if vni.VLANID != 0 {
					count++
				}
				if vni.InnerVLANID != 0 {
					count++
				}
				for _, value := range []string{vni.AccessInterface, vni.GatewayAddress, vni.GatewayAddressV6, vni.ESI, vni.RedundancyMode} {
					if value != "" {
						count++
					}
				}
				if vni.DFPreference != 0 {
					count++
				}
				if vni.RoutingInstance != "" {
					count++
				}
				if vni.RouteDistinguisher != "" {
					count++
				}
				if vni.VRFTarget != "" {
					count++
				}
				count += len(vni.VRFTargetImport)
				count += len(vni.VRFTargetExport)
				if vni.SourceInterface != "" {
					count++
				}
				if vni.SourceAddress != "" {
					count++
				}
				if vni.MulticastGroup != "" {
					count++
				}
				if vni.RemoteVTEP != "" {
					count++
				}
			}
		}
		if cfg.Protocols.OSPF != nil {
			count++ // <ospf>
			if cfg.Protocols.OSPF.RouterID != "" {
				count++
			}
			for _, area := range cfg.Protocols.OSPF.Areas {
				count += 3 // <area> + <name> + <area-id>
				for _, ospfIface := range area.Interfaces {
					count += 2 // <interface> + <name>
					if ospfIface.Passive {
						count++
					}
					if ospfIface.Metric > 0 {
						count++
					}
					if ospfIface.PrioritySet || ospfIface.Priority > 0 {
						count++
					}
					if ospfIface.BFD || ospfIface.BFDProfile != "" {
						count++
					}
					if ospfIface.BFDProfile != "" {
						count++
					}
				}
			}
		}
		if cfg.Protocols.OSPF3 != nil {
			count++ // <ospf3>
			if cfg.Protocols.OSPF3.RouterID != "" {
				count++
			}
			for _, area := range cfg.Protocols.OSPF3.Areas {
				count += 3 // <area> + <name> + <area-id>
				for _, ospfIface := range area.Interfaces {
					count += 2 // <interface> + <name>
					if ospfIface.Passive {
						count++
					}
					if ospfIface.Metric > 0 {
						count++
					}
					if ospfIface.PrioritySet || ospfIface.Priority > 0 {
						count++
					}
					if ospfIface.BFD || ospfIface.BFDProfile != "" {
						count++
					}
					if ospfIface.BFDProfile != "" {
						count++
					}
				}
			}
		}
		if s := cfg.Protocols.SegmentRouting; s != nil {
			count += 2 + 3*len(s.LocalSIDs) + 5*len(s.Labels) + 3*len(s.Steering)
			for _, policy := range s.Policies {
				count += 4 + len(policy.Segments)
			}
		}
		if i := cfg.Protocols.ISIS; i != nil {
			count += 2 + len(i.Interfaces) + len(i.Passive)
		}
		if l := cfg.Protocols.LDP; l != nil {
			count += 2 + len(l.Interfaces)
		}
		if cfg.Protocols.MPLS != nil && len(cfg.Protocols.MPLS.Interfaces) > 0 {
			count++ // <mpls>
			count += len(cfg.Protocols.MPLS.Interfaces)
		}
		if cfg.Protocols.VRRP != nil && len(cfg.Protocols.VRRP.Groups) > 0 {
			count++ // <vrrp>
			for _, group := range cfg.Protocols.VRRP.Groups {
				if group == nil {
					continue
				}
				count += 2 // <group> + <name>
				if group.Interface != "" {
					count++
				}
				if group.VirtualAddress != "" {
					count++
				}
				if group.Priority != 0 {
					count++
				}
				if group.AdvertisementIntervalMS != 0 {
					count++
				}
				if group.Preempt || group.PreemptSet {
					count++
				}
			}
		}
	}

	if cfg.NAT64 != nil {
		count += 5 + len(cfg.NAT64.Pool)
	}
	if cfg.NAT44 != nil {
		count += 6 + len(cfg.NAT44.Pool)
	}
	if cfg.IPFIX != nil {
		count += 5
		for _, mode := range cfg.IPFIX.Interfaces {
			if mode == "inet" {
				count++
			} else {
				count += 3
			}
		}
	}
	if cfg.ClassOfService != nil {
		count++ // <class-of-service>
		if len(cfg.ClassOfService.ForwardingClasses) > 0 {
			count++ // <forwarding-classes>
			for _, fc := range cfg.ClassOfService.ForwardingClasses {
				if fc != nil {
					count += 3 // <forwarding-class> + <name> + <queue>
				}
			}
		}
		if len(cfg.ClassOfService.TrafficControlProfiles) > 0 {
			count++ // <traffic-control-profiles>
			for _, profile := range cfg.ClassOfService.TrafficControlProfiles {
				if profile == nil {
					continue
				}
				count += 2 // <traffic-control-profile> + <name>
				if profile.PriorityDSCP != "" {
					count++
				}
				if profile.PriorityRate != 0 {
					count++
				}
				if profile.DefaultRate != 0 {
					count++
				}
				if profile.PolicingRate != 0 {
					count++
				}
				if profile.BurstSize != 0 {
					count++
				}
				if profile.MarkDSCP != "" {
					count++
				}
				if profile.ShapingRate != 0 {
					count++
				}
				if profile.SchedulerMap != "" {
					count++
				}
			}
		}
		if len(cfg.ClassOfService.Interfaces) > 0 {
			count++ // <interfaces>
			for _, iface := range cfg.ClassOfService.Interfaces {
				if iface == nil {
					continue
				}
				count += 2 // <interface> + <name>
				if iface.OutputTrafficControlProfile != "" {
					count++
				}
			}
		}
	}

	if cfg.Security != nil {
		if (cfg.Security.NETCONF != nil && cfg.Security.NETCONF.SSH != nil && cfg.Security.NETCONF.SSH.Port != 0) || cfg.Security.RateLimit != nil {
			count++ // <security>
		}
		if cfg.Security.NETCONF != nil && cfg.Security.NETCONF.SSH != nil && cfg.Security.NETCONF.SSH.Port != 0 {
			count += 3 // <netconf> + <ssh> + <port>
		}
		if cfg.Security.RateLimit != nil {
			count++ // <rate-limit>
			if cfg.Security.RateLimit.PerIP != 0 {
				count++
			}
			if cfg.Security.RateLimit.PerUser != 0 {
				count++
			}
		}
	}

	return count
}

func serviceElementCount(enabled bool, listenAddress string, port int, community string) int {
	if !enabled && listenAddress == "" && port == 0 && community == "" {
		return 0
	}
	count := 1
	if enabled {
		count++
	}
	if listenAddress != "" {
		count++
	}
	if port != 0 {
		count++
	}
	if community != "" {
		count++
	}
	return count
}

// ValidateXMLSecurity performs token-based DTD/ENTITY detection per Phase 2 Step 2
func ValidateXMLSecurity(data []byte) error {
	decoder := xml.NewDecoder(bytes.NewReader(data))
	decoder.Strict = true
	decoder.Entity = nil

	for {
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return NewRPCError(ErrorTypeRPC, ErrorTagMalformedMessage,
				fmt.Sprintf("invalid XML: %v", err)).
				WithPath("/rpc")
		}

		switch t := token.(type) {
		case xml.Directive:
			// Reject DOCTYPE, ENTITY directives (case-insensitive)
			directive := strings.ToUpper(string(t))
			if strings.HasPrefix(directive, "DOCTYPE") {
				return NewRPCError(ErrorTypeRPC, ErrorTagMalformedMessage,
					"DTD declarations are not allowed").
					WithPath("/rpc").
					WithBadElement("DOCTYPE")
			}
			if strings.HasPrefix(directive, "ENTITY") {
				return NewRPCError(ErrorTypeRPC, ErrorTagMalformedMessage,
					"ENTITY declarations are not allowed").
					WithPath("/rpc").
					WithBadElement("ENTITY")
			}
		}
	}

	return nil
}

// ValidateFilterDepthAndSize validates filter depth and size per Phase 2 Step 3
func ValidateFilterDepthAndSize(rpcName string, filter *Filter) error {
	if filter == nil {
		return nil
	}
	filterType := normalizedFilterType(filter)
	switch filterType {
	case "xpath":
		return validateXPathFilterDepthAndSize(rpcName, filter)
	case "", "subtree":
	default:
		return ErrUnsupportedFilterType(rpcName, filterType)
	}
	if len(filter.Content) == 0 {
		return nil
	}

	depth, count, err := calculateSubtreeFilterStats(filter)
	if err != nil {
		var attrErr *subtreeFilterElementAttrError
		if errors.As(err, &attrErr) {
			return ErrInvalidFilter(rpcName, attrErr.Error())
		}
		return NewRPCError(ErrorTypeRPC, ErrorTagMalformedMessage,
			fmt.Sprintf("invalid subtree filter XML: %v", err)).
			WithPath(fmt.Sprintf("/rpc/%s/filter", rpcName)).
			WithBadElement("filter")
	}
	if depth > MaxXMLDepth {
		return NewRPCError(ErrorTypeProtocol, ErrorTagInvalidValue,
			fmt.Sprintf("filter exceeds maximum depth limit (%d)", MaxXMLDepth)).
			WithPath(fmt.Sprintf("/rpc/%s/filter", rpcName)).
			WithAppTag("depth-limit")
	}

	if count > MaxXMLElements {
		return NewRPCError(ErrorTypeProtocol, ErrorTagInvalidValue,
			fmt.Sprintf("filter exceeds maximum element limit (%d)", MaxXMLElements)).
			WithPath(fmt.Sprintf("/rpc/%s/filter", rpcName)).
			WithAppTag("size-limit")
	}

	return nil
}

func validateXPathFilterDepthAndSize(rpcName string, filter *Filter) error {
	selectExpr := ""
	if filter != nil {
		selectExpr = filter.Select
	}
	selectExpr = strings.TrimSpace(selectExpr)
	if len(selectExpr) > MaxXPathExpressionSize {
		return NewRPCError(ErrorTypeProtocol, ErrorTagInvalidValue,
			fmt.Sprintf("xpath filter exceeds maximum expression size limit (%d bytes)", MaxXPathExpressionSize)).
			WithPath(fmt.Sprintf("/rpc/%s/filter", rpcName)).
			WithAppTag("size-limit")
	}

	xpathFilter, err := parseFilterXPathWithNamespaces(filter)
	if err != nil {
		if rpcErr := validateExperimentalXPathFilter(rpcName, filter); rpcErr != nil {
			return rpcErr
		}
		return nil
	}
	if xpathFilter == nil {
		return nil
	}
	if len(xpathFilter.Segments) > MaxXMLDepth {
		return NewRPCError(ErrorTypeProtocol, ErrorTagInvalidValue,
			fmt.Sprintf("xpath filter exceeds maximum depth limit (%d)", MaxXMLDepth)).
			WithPath(fmt.Sprintf("/rpc/%s/filter", rpcName)).
			WithAppTag("depth-limit")
	}
	return nil
}

func calculateSubtreeFilterStats(filter *Filter) (int, int, error) {
	if filter == nil {
		return 0, 0, nil
	}
	paths, err := filter.parseElementPaths()
	if err != nil {
		return 0, 0, err
	}
	maxDepth := 0
	for _, path := range paths {
		if len(path) > maxDepth {
			maxDepth = len(path)
		}
	}
	return maxDepth, len(paths), nil
}

// max returns the maximum of two integers
func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// ValidateProtocolNamespace validates protocol element namespace per Phase 2 Step 2
func ValidateProtocolNamespace(elem xml.Name) error {
	if elem.Space != NetconfBaseNS {
		return NewRPCError(ErrorTypeProtocol, ErrorTagUnknownNamespace,
			"invalid namespace for protocol element").
			WithPath("/rpc/" + elem.Local).
			WithBadNamespace(elem.Space)
	}
	return nil
}
