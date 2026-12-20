package config

import (
	"strings"
	"testing"
)

func TestTruncatedConfigurationStatements(t *testing.T) {
	// No proper prefix of these commands is a complete statement.
	const commands = `system host-name edge
system configuration-database max-configurations 50
system services web-ui enabled true
system services web-ui listen-address 127.0.0.1
system services web-ui port 8080
system services prometheus enabled true
system services prometheus listen-address 127.0.0.1
system services prometheus port 9100
system services snmp community example
chassis cluster node primary address 192.0.2.1
chassis cluster node primary priority 20
chassis cluster sync etcd endpoint "https://127.0.0.1:2379"
interfaces ge-0/0/0 description uplink
interfaces ge-0/0/0 ether-options 802.3ad ae0
interfaces ae0 aggregated-ether-options lacp active
interfaces ae0 unit 7 vlan-id 107
interfaces ae0 unit 7 family inet address 192.0.2.1/24
interfaces ae0 unit 7 family inet filter output edge
routing-options autonomous-system 65000
routing-options router-id 192.0.2.1
routing-options static route 192.0.2.0/24 next-hop 198.51.100.1
routing-instances blue instance-type vrf
routing-instances blue route-distinguisher 65000:100
routing-instances blue vrf-target import target:65000:100
routing-instances blue vrf-import IMPORT
routing-instances blue vrf-export EXPORT
routing-instances blue interface ge-0/0/0
policy-options prefix-list customers 192.0.2.0/24
policy-options policy-statement edge term ok from prefix-list customers
policy-options policy-statement edge term ok from protocol bgp
policy-options policy-statement edge term ok from neighbor 192.0.2.1
policy-options policy-statement edge term ok from as-path "^65000"
policy-options policy-statement edge term ok from validation-state valid
policy-options policy-statement edge term ok then community 65000:1
policy-options policy-statement edge term ok then local-preference 200
class-of-service forwarding-class voice queue 7
class-of-service traffic-control-profile wan shaping-rate 10000000
class-of-service traffic-control-profile wan scheduler-map priority
class-of-service traffic-control-profile wan burst-size 10000
class-of-service interfaces ge-0/0/0 output-traffic-control-profile wan
security netconf ssh port 830
security netconf ssh listen-address 127.0.0.1
security users user alice role admin
security rate-limit per-ip 60
firewall family inet filter edge term dns from protocol udp
firewall family inet filter edge term dns then accept
forwarding-options nat44 inside-interface ge-0/0/0
forwarding-options nat64 outside-interface ge-0/0/1
forwarding-options ipfix collector-address 192.0.2.1`
	seen := map[string]bool{}
	for _, cmd := range strings.Split(commands, "\n") {
		line := "set " + cmd
		if _, err := NewParser(strings.NewReader(line)).Parse(); err != nil {
			t.Errorf("complete statement %q: %v", line, err)
			continue
		}
		for {
			i := strings.LastIndexByte(line, ' ')
			if i < 0 || seen[line[:i]] {
				break
			}
			line = line[:i]
			seen[line] = true
			if cfg, err := NewParser(strings.NewReader(line + "\nset system host-name after")).Parse(); err == nil || cfg != nil {
				t.Errorf("accepted truncated statement %q", line)
			}
		}
	}
}
