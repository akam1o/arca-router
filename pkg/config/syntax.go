package config

import (
	"fmt"
	"sort"
	"strings"
)

// SyntaxNode describes one keyword of the set-command grammar. The parser
// stays authoritative for validation; this tree drives hierarchy navigation,
// completion, context help and abbreviation in the CLI.
type SyntaxNode struct {
	// Name is the keyword. An empty name matches any token, as for the
	// interface name under "interfaces".
	Name string
	// Arg names the value that follows the keyword, such as "<name>". A
	// keyword and its value form one hierarchy level.
	Arg string
	// Values lists the fixed choices for Arg.
	Values []string
	// Rest makes Arg consume all remaining tokens.
	Rest bool
	Help string
	// Inline marks children as the continuation of one statement. Such a
	// node is not a hierarchy level.
	Inline bool
	// Options lets children repeat in any order on one statement.
	Options  bool
	Children []*SyntaxNode
}

// SyntaxLevel is one hierarchy level matched by Walk.
type SyntaxLevel struct {
	Node *SyntaxNode
	// End is the number of path tokens up to and including this level.
	End int
}

// SyntaxMatch is the result of walking a token path through the grammar.
type SyntaxMatch struct {
	// Node is where the next keyword is looked up.
	Node   *SyntaxNode
	Levels []SyntaxLevel
	// Tokens is the consumed path with abbreviated keywords expanded.
	Tokens []string
	// NeedArg reports that the last keyword still requires its value.
	NeedArg bool
}

// Editable reports whether the node is a hierarchy level that "edit" can enter.
func (n *SyntaxNode) Editable() bool {
	return n != nil && len(n.Children) > 0 && !n.Inline
}

// Label returns the keyword as shown in help and completion output.
func (n *SyntaxNode) Label() string {
	if n.Name == "" {
		return n.Arg
	}
	return n.Name
}

// Keywords returns the child keywords in sorted order.
func (n *SyntaxNode) Keywords() []string {
	var names []string
	for _, child := range n.Children {
		if child.Name != "" {
			names = append(names, child.Name)
		}
	}
	sort.Strings(names)
	return names
}

func (n *SyntaxNode) wildcard() *SyntaxNode {
	for _, child := range n.Children {
		if child.Name == "" {
			return child
		}
	}
	return nil
}

// child resolves a keyword below n. A unique prefix is accepted unless the
// position also takes a free-form value, where a short word may be the value.
func (n *SyntaxNode) child(token string) (*SyntaxNode, error) {
	var matches []*SyntaxNode
	for _, child := range n.Children {
		if child.Name == token {
			return child, nil
		}
		if child.Name != "" && strings.HasPrefix(child.Name, token) {
			matches = append(matches, child)
		}
	}
	if wild := n.wildcard(); wild != nil {
		return wild, nil
	}
	switch len(matches) {
	case 0:
		return nil, nil
	case 1:
		return matches[0], nil
	}
	names := make([]string, len(matches))
	for i, match := range matches {
		names[i] = match.Name
	}
	sort.Strings(names)
	return nil, fmt.Errorf("'%s' is ambiguous; possible completions: %s", token, strings.Join(names, ", "))
}

// Walk follows path from n as far as the grammar matches and returns the
// position reached. Compare len(Tokens) with len(path) to detect an unknown
// keyword. An ambiguous abbreviation is an error.
func (n *SyntaxNode) Walk(path []string) (SyntaxMatch, error) {
	match := SyntaxMatch{Node: n}
	for i := 0; i < len(path); {
		next, err := match.Node.child(path[i])
		if err != nil {
			return match, err
		}
		if next == nil {
			return match, nil
		}
		if next.Name == "" {
			match.Tokens = append(match.Tokens, path[i])
			i++
		} else {
			match.Tokens = append(match.Tokens, next.Name)
			i++
			if next.Arg != "" {
				if i == len(path) {
					match.NeedArg = true
					match.Levels = append(match.Levels, SyntaxLevel{Node: next, End: i})
					match.Node = next
					return match, nil
				}
				end := i + 1
				if next.Rest {
					end = len(path)
				}
				match.Tokens = append(match.Tokens, path[i:end]...)
				i = end
			}
		}
		match.Levels = append(match.Levels, SyntaxLevel{Node: next, End: i})
		if len(next.Children) > 0 || !match.Node.Options {
			match.Node = next
		}
	}
	return match, nil
}

var syntaxRoot = buildSyntax()

// Syntax returns the root of the set-command grammar.
func Syntax() *SyntaxNode {
	return syntaxRoot
}

func group(name, help string, children ...*SyntaxNode) *SyntaxNode {
	return &SyntaxNode{Name: name, Help: help, Children: children}
}

func keyed(name, arg, help string, children ...*SyntaxNode) *SyntaxNode {
	return &SyntaxNode{Name: name, Arg: arg, Help: help, Children: children}
}

func leaf(name, arg, help string, values ...string) *SyntaxNode {
	return &SyntaxNode{Name: name, Arg: arg, Help: help, Values: values}
}

func flag(name, help string) *SyntaxNode {
	return &SyntaxNode{Name: name, Help: help}
}

func choices(n *SyntaxNode, values ...string) *SyntaxNode {
	n.Values = values
	return n
}

func inline(n *SyntaxNode) *SyntaxNode {
	n.Inline = true
	return n
}

func options(n *SyntaxNode) *SyntaxNode {
	n.Options = true
	return n
}

func buildSyntax() *SyntaxNode {
	boolean := []string{"true", "false"}
	listener := func(extra ...*SyntaxNode) []*SyntaxNode {
		return append([]*SyntaxNode{
			leaf("enabled", "<true|false>", "Enable the service", boolean...),
			leaf("listen-address", "<address>", "Address to listen on"),
			leaf("port", "<port>", "Port to listen on"),
		}, extra...)
	}
	vrfTarget := func() *SyntaxNode {
		return inline(group("vrf-target", "Route target community",
			leaf("import", "<target>", "Import route target"),
			leaf("export", "<target>", "Export route target"),
			&SyntaxNode{Arg: "<target>", Help: "Route target for import and export"}))
	}
	bfdTimers := func(extra ...*SyntaxNode) []*SyntaxNode {
		return append([]*SyntaxNode{
			leaf("detect-multiplier", "<count>", "Missed packets before the session is down"),
			leaf("receive-interval", "<milliseconds>", "Minimum receive interval"),
			leaf("transmit-interval", "<milliseconds>", "Minimum transmit interval"),
			flag("echo-mode", "Enable echo mode"),
			flag("passive-mode", "Wait for the peer to start the session"),
		}, extra...)
	}
	bfdLiveness := func(extra ...*SyntaxNode) *SyntaxNode {
		return options(inline(group("bfd-liveness-detection", "Enable BFD liveness detection",
			append([]*SyntaxNode{leaf("profile", "<name>", "BFD profile")}, extra...)...)))
	}
	ospf := func(name, help string) *SyntaxNode {
		return group(name, help,
			leaf("router-id", "<router-id>", "Router identifier"),
			keyed("area", "<area-id>", "OSPF area",
				options(keyed("interface", "<interface>", "Interface in the area",
					flag("passive", "Advertise the interface without forming adjacencies"),
					leaf("metric", "<metric>", "Interface cost"),
					leaf("priority", "<priority>", "Designated router priority"),
					bfdLiveness()))))
	}
	nat := func(name, help string, extra ...*SyntaxNode) *SyntaxNode {
		return group(name, help, append([]*SyntaxNode{
			leaf("inside-interface", "<interface>", "Interface facing translated hosts"),
			leaf("outside-interface", "<interface>", "Interface facing the translated side"),
			leaf("pool-address", "<address>", "Translation pool address"),
			leaf("udp-timeout", "<seconds>", "UDP session timeout"),
		}, extra...)...)
	}

	return &SyntaxNode{Children: []*SyntaxNode{
		group("system", "System parameters",
			leaf("host-name", "<name>", "Hostname of this router"),
			group("configuration-database", "Configuration history",
				leaf("max-configurations", "<count>", "Revisions to keep, including the current one")),
			group("login", "Management users",
				keyed("user", "<name>", "User",
					leaf("class", "<class>", "Login class", "super-user", "operator", "read-only"),
					group("authentication", "Authentication methods",
						leaf("encrypted-password", "<hash>", "Password hash (argon2id)"),
						flag(PasswordPromptStatement, "Prompt for a password, stored as a hash"),
						leaf("plain-text-password-value", "<password>", "Password in clear text, stored as a hash"),
						leaf("ssh-ed25519", "<public-key>", "Ed25519 public key"),
						leaf("ssh-ecdsa", "<public-key>", "ECDSA public key"),
						leaf("ssh-rsa", "<public-key>", "RSA public key"),
						leaf("ssh-dsa", "<public-key>", "DSA public key")))),
			group("services", "Management services",
				group("netconf", "NETCONF",
					group("ssh", "NETCONF over SSH",
						flag("disable", "Keep the settings but stop the service"),
						leaf("listen-address", "<address>", "Address to listen on"),
						leaf("port", "<port>", "Port to listen on"))),
				group("web-ui", "Web UI", listener()...),
				group("prometheus", "Prometheus exporter", listener()...))),
		group("snmp", "SNMP agent",
			inline(keyed("community", "<community>", "Community",
				leaf("authorization", "<authorization>", "Access level", "read-only"))),
			flag("disable", "Keep the settings but stop the agent"),
			leaf("listen-address", "<address>", "Address to listen on"),
			leaf("port", "<port>", "Port to listen on")),
		group("chassis", "Chassis parameters",
			group("cluster", "Cluster membership",
				leaf("enabled", "<true|false>", "Enable clustering", boolean...),
				keyed("node", "<name>", "Cluster node",
					leaf("address", "<address>", "Node address"),
					leaf("priority", "<priority>", "Node priority")),
				group("sync", "Configuration synchronization",
					group("etcd", "etcd datastore",
						leaf("endpoint", "<url>", "etcd endpoint"))))),
		group("interfaces", "Interface configuration",
			&SyntaxNode{Arg: "<interface-name>", Help: "Interface name", Children: []*SyntaxNode{
				leaf("description", "<text>", "Text description of the interface"),
				group("gigether-options", "Ethernet options",
					leaf("802.3ad", "<aeN>", "Join an aggregated Ethernet bundle")),
				group("aggregated-ether-options", "Aggregated Ethernet options",
					group("lacp", "LACP mode",
						flag("active", "Initiate LACP"),
						flag("passive", "Respond to LACP"))),
				keyed("unit", "<unit-number>", "Logical unit",
					leaf("vlan-id", "<1-4094>", "VLAN identifier"),
					choices(keyed("family", "<family>", "Protocol family",
						leaf("address", "<address/prefix-length>", "Interface address"),
						group("filter", "Firewall filter",
							leaf("input", "<filter>", "Filter for received packets"),
							leaf("output", "<filter>", "Filter for transmitted packets"))), "inet", "inet6")),
			}}),
		group("routing-options", "Protocol-independent routing options",
			leaf("autonomous-system", "<as-number>", "Autonomous system number"),
			leaf("router-id", "<router-id>", "Router identifier"),
			group("static", "Static routes",
				options(keyed("route", "<prefix>", "Static route",
					leaf("next-hop", "<address>", "Next hop to the destination"),
					leaf("preference", "<preference>", "Preference of the route"),
					bfdLiveness(
						leaf("local-address", "<address>", "BFD source address"),
						flag("multihop", "Use multihop BFD")))))),
		group("routing-instances", "Routing instances",
			&SyntaxNode{Arg: "<instance-name>", Help: "Routing instance name", Children: []*SyntaxNode{
				leaf("instance-type", "<type>", "Type of routing instance", "vrf"),
				leaf("route-distinguisher", "<rd>", "Route distinguisher"),
				vrfTarget(),
				leaf("vrf-import", "<policy>", "Import policy"),
				leaf("vrf-export", "<policy>", "Export policy"),
				leaf("interface", "<interface>", "Interface in this routing instance"),
			}}),
		group("protocols", "Routing protocols",
			group("bgp", "BGP",
				inline(group("flowspec", "Flow specification",
					inline(keyed("neighbor", "<address>", "Neighbor sending flow routes",
						leaf("input-interface", "<interface>", "Interface where flow routes apply"))))),
				leaf("rpki-cache", "<address:port>", "RPKI cache server"),
				keyed("group", "<group-name>", "Peer group",
					leaf("type", "<type>", "Type of peer group", "internal", "external"),
					inline(choices(keyed("family", "<family>", "Address family",
						flag("unicast", "Unicast routes")), "inet-vpn", "inet6-vpn")),
					keyed("neighbor", "<address>", "BGP neighbor",
						leaf("peer-as", "<as-number>", "Autonomous system of the neighbor"),
						leaf("description", "<text>", "Text description of the neighbor"),
						leaf("local-address", "<address>", "Local address of the session"),
						bfdLiveness()),
					leaf("import", "<policy>", "Import policy"),
					leaf("export", "<policy>", "Export policy"))),
			ospf("ospf", "OSPFv2"),
			ospf("ospf3", "OSPFv3"),
			group("isis", "IS-IS",
				leaf("net", "<net>", "Network entity title"),
				inline(keyed("interface", "<interface>", "IS-IS interface",
					flag("passive", "Advertise the interface without forming adjacencies")))),
			group("ldp", "LDP",
				leaf("transport-address", "<address>", "Transport address"),
				leaf("interface", "<interface>", "LDP interface")),
			group("mpls", "MPLS",
				leaf("interface", "<interface>", "MPLS interface")),
			group("bfd", "BFD",
				keyed("profile", "<name>", "BFD profile", bfdTimers()...),
				keyed("peer", "<address>", "BFD peer", bfdTimers(
					leaf("local-address", "<address>", "Local address of the session"),
					leaf("interface", "<interface>", "Interface of the session"),
					leaf("vrf", "<name>", "Routing instance of the session"),
					flag("multihop", "Use multihop BFD"),
					leaf("profile", "<name>", "BFD profile"),
					flag("shutdown", "Disable the session"))...)),
			group("vrrp", "VRRP",
				keyed("group", "<group-id>", "VRRP group",
					leaf("interface", "<interface>", "Interface of the group"),
					leaf("virtual-address", "<address>", "Virtual address"),
					leaf("priority", "<priority>", "Election priority"),
					leaf("advertisement-interval-ms", "<milliseconds>", "Advertisement interval"),
					flag("preempt", "Preempt a lower-priority master"))),
			group("evpn", "EVPN",
				keyed("vni", "<vni>", "VXLAN network identifier",
					leaf("type", "<type>", "VNI type", "l2", "l3"),
					leaf("bridge-domain", "<id>", "Bridge domain"),
					leaf("vlan-id", "<vlan-id>", "VLAN identifier"),
					leaf("inner-vlan-id", "<vlan-id>", "Inner VLAN identifier"),
					leaf("routing-instance", "<name>", "Routing instance"),
					leaf("route-distinguisher", "<rd>", "Route distinguisher"),
					vrfTarget(),
					leaf("gateway-address", "<address/prefix-length>", "IPv4 gateway address"),
					leaf("gateway-address-v6", "<address/prefix-length>", "IPv6 gateway address"),
					leaf("esi", "<esi>", "Ethernet segment identifier"),
					leaf("redundancy-mode", "<mode>", "Multihoming mode", "all-active", "single-active"),
					leaf("df-preference", "<preference>", "Designated forwarder preference"),
					leaf("access-interface", "<interface>", "Access interface"),
					leaf("source-interface", "<interface>", "VTEP source interface"),
					leaf("source-address", "<address>", "VTEP source address"),
					leaf("multicast-group", "<address>", "Multicast group for flooding"),
					leaf("remote-vtep", "<address>", "Static remote VTEP"))),
			group("segment-routing", "Segment routing",
				leaf("locator", "<prefix>", "SRv6 locator"),
				inline(keyed("local-sid", "<address>", "Local SRv6 SID",
					leaf("behavior", "<behavior>", "SID behavior", "end", "end.dt4", "end.dt6"))),
				inline(keyed("local-label", "<label>", "Local MPLS label",
					flag("lookup-inet", "Pop the label and look up the IPv4 table"),
					inline(keyed("interface", "<interface>", "Outgoing interface",
						inline(keyed("next-hop", "<address>", "Next hop",
							leaf("out-label", "<label|pop>", "Outgoing label"))))))),
				inline(keyed("policy", "<name>", "Segment routing policy",
					inline(keyed("binding-sid", "<sid>", "Binding SID",
						inline(keyed("source", "<address>", "Source address",
							&SyntaxNode{Name: "segment-list", Arg: "<sid>...", Rest: true, Help: "Ordered segments"})),
						&SyntaxNode{Name: "segment-list", Arg: "<sid>...", Rest: true, Help: "Ordered segments"})))),
				inline(keyed("steering", "<prefix>", "Steer a prefix into a policy",
					leaf("policy", "<name>", "Segment routing policy"))))),
		group("policy-options", "Routing policy",
			keyed("prefix-list", "<name>", "Prefix list",
				&SyntaxNode{Arg: "<prefix>", Help: "Prefix in the list"}),
			keyed("policy-statement", "<name>", "Routing policy",
				keyed("term", "<name>", "Policy term",
					group("from", "Match conditions",
						leaf("prefix-list", "<name>", "Match a prefix list"),
						leaf("protocol", "<protocol>", "Match the source protocol"),
						leaf("neighbor", "<address>", "Match the advertising neighbor"),
						leaf("validation-state", "<state>", "Match the RPKI state", "valid", "invalid", "unknown"),
						leaf("as-path", "<regex>", "Match the AS path")),
					group("then", "Actions",
						flag("accept", "Accept the route"),
						flag("reject", "Reject the route"),
						leaf("local-preference", "<preference>", "Set the local preference"),
						leaf("community", "<community>", "Set the community"))))),
		group("firewall", "Firewall filters",
			choices(keyed("family", "<family>", "Protocol family",
				keyed("filter", "<name>", "Firewall filter",
					keyed("term", "<name>", "Filter term",
						group("from", "Match conditions",
							leaf("source-address", "<prefix>", "Match the source address"),
							leaf("destination-address", "<prefix>", "Match the destination address"),
							leaf("protocol", "<protocol>", "Match the IP protocol"),
							leaf("source-port", "<port>", "Match the source port"),
							leaf("destination-port", "<port>", "Match the destination port")),
						leaf("then", "<action>", "Action", "accept", "discard")))), "inet", "inet6")),
		group("class-of-service", "Class of service",
			group("forwarding-classes", "Forwarding classes",
				inline(keyed("class", "<name>", "Forwarding class",
					leaf("queue-num", "<queue>", "Queue number")))),
			keyed("traffic-control-profiles", "<name>", "Traffic control profile",
				leaf("shaping-rate", "<rate>", "Shaping rate"),
				leaf("scheduler-map", "<name>", "Scheduler map"),
				leaf("policing-rate", "<rate>", "Policing rate"),
				leaf("burst-size", "<bytes>", "Policing burst size"),
				leaf("mark-dscp", "<dscp>", "DSCP to mark"),
				leaf("priority-rate", "<rate>", "Priority queue rate"),
				leaf("default-rate", "<rate>", "Default queue rate"),
				leaf("priority-dscp", "<dscp>", "DSCP of the priority queue")),
			group("interfaces", "Interface bindings",
				&SyntaxNode{Arg: "<interface-name>", Help: "Interface name", Children: []*SyntaxNode{
					leaf("output-traffic-control-profile", "<name>", "Traffic control profile for output"),
				}})),
		group("forwarding-options", "Forwarding options",
			nat("nat44", "NAT44", leaf("session-limit", "<count>", "Sessions per thread")),
			nat("nat64", "NAT64"),
			group("ipfix", "IPFIX export",
				leaf("source-address", "<address>", "Exporter source address"),
				leaf("collector-address", "<address>", "Collector address"),
				leaf("collector-port", "<port>", "Collector port"),
				inline(keyed("interface", "<interface>", "Monitored interface",
					leaf("family", "<family>", "Address family to monitor", "inet", "inet6", "dual"))))),
		group("security", "Management security",
			group("rate-limit", "Request rate limits",
				leaf("per-ip", "<1-1000>", "Limit per source address"),
				leaf("per-user", "<1-1000>", "Limit per user"))),
	}}
}
