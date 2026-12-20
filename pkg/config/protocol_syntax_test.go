package config

import (
	"strings"
	"testing"
)

func TestProtocolMissingOperands(t *testing.T) {
	// Each fragment requires at least one more operand. A subsequent valid
	// statement must not supply it or leave a partially parsed configuration.
	for prefix, fields := range map[string]string{
		"evpn":                                  "vni",
		"evpn vni 5000":                         "type bridge-domain vlan-id inner-vlan-id routing-instance route-distinguisher vrf-target gateway-address gateway-address-v6 esi redundancy-mode df-preference access-interface source-interface source-address multicast-group remote-vtep",
		"evpn vni 5000 vrf-target":              "import export",
		"bfd":                                   "profile peer",
		"bfd profile fast":                      "detect-multiplier receive-interval transmit-interval",
		"bfd peer 192.0.2.1":                    "local-address interface vrf profile detect-multiplier receive-interval transmit-interval",
		"mpls":                                  "interface",
		"vrrp":                                  "group",
		"vrrp group 1":                          "interface virtual-address priority advertisement-interval-ms",
		"bgp":                                   "group rpki-cache flowspec",
		"bgp flowspec":                          "neighbor",
		"bgp group edge":                        "type family neighbor import export",
		"bgp group edge neighbor 192.0.2.1":     "peer-as description local-address",
		"bgp group edge neighbor 192.0.2.1 bfd": "profile",
		"ospf":                                  "area router-id",
		"ospf area 0":                           "interface",
		"ospf area 0 interface ge-0/0/0":        "metric priority",
		"ospf area 0 interface ge-0/0/0 bfd":    "profile",
	} {
		for _, field := range strings.Fields(fields) {
			stmt := prefix + " " + field
			for _, suffix := range []string{"", "\nset system host-name next\n"} {
				cfg, err := NewParser(strings.NewReader("set protocols " + stmt + suffix)).Parse()
				if err == nil || cfg != nil {
					t.Errorf("incomplete statement accepted: %q", stmt+suffix)
				}
			}
		}
	}
}

func TestInvalidProtocolArguments(t *testing.T) {
	const overflow = "18446744073709551616"
	for _, stmt := range []string{
		"", "evpn", "evpn vni " + overflow, "evpn vni 7", "evpn vni 7 vlan-id 0", "evpn vni 7 inner-vlan-id 4095", "evpn vni 7 df-preference 65536",
		"bfd", "bfd profile fast", "bfd peer 192.0.2.1", "bfd peer 192.0.2.1 receive-interval " + overflow,
		"mpls", "vrrp", "vrrp group 1", "vrrp group 1 priority " + overflow, "vrrp group 1 advertisement-interval-ms 11",
		"bgp", "bgp group edge", "bgp group edge type private", "bgp group edge family inet unicast", "bgp group edge family inet-vpn multicast",
		"bgp flowspec neighbor 192.0.2.1", "bgp group edge neighbor 192.0.2.1", "bgp group edge neighbor 192.0.2.1 peer-as 0",
		"bgp group edge neighbor 192.0.2.1 peer-as 4294967296", "bgp group edge neighbor 192.0.2.1 peer-as " + overflow,
		"ospf", "ospf area 0", "ospf area 0 interface ge-0/0/0 metric " + overflow, "ospf area 0 interface ge-0/0/0 priority " + overflow,
	} {
		if _, err := NewParser(strings.NewReader("set protocols " + stmt)).Parse(); err == nil {
			t.Errorf("accepted %q", stmt)
		}
	}
}

func TestProtocolOptionsSurviveSerialization(t *testing.T) {
	const text = `set protocols bfd profile fast echo-mode
set protocols bfd peer 192.0.2.1 vrf blue
set protocols bfd peer 192.0.2.1 detect-multiplier 255
set protocols bfd peer 192.0.2.1 receive-interval 60000
set protocols bfd peer 192.0.2.1 transmit-interval 100
set protocols bfd peer 192.0.2.1 echo-mode
set protocols bfd peer 192.0.2.1 passive-mode
set protocols bgp group edge family inet-vpn unicast
set protocols bgp group edge family inet6-vpn unicast
set protocols bgp group edge neighbor 192.0.2.1 peer-as 4294967295
set protocols bgp flowspec neighbor 192.0.2.1 input-interface ge-0/0/0
set protocols bgp rpki-cache 192.0.2.2:3323`
	cfg, err := NewParser(strings.NewReader(text)).Parse()
	if err != nil {
		t.Fatal(err)
	}
	out := ToSetCommands(cfg)
	for _, line := range strings.Split(text, "\n") {
		if !strings.Contains(out, line) {
			t.Errorf("missing %q in %s", line, out)
		}
	}
}
