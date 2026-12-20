package grpc

import (
	"strings"
	"testing"
)

func TestCandidateReplacesSingleValuedSettings(t *testing.T) {
	const changes = `system configuration-database max-configurations|20|100
system services web-ui port|8080|8081
system services prometheus enabled|true|false
system services snmp listen-address|127.0.0.1|::1
security netconf ssh port|830|1830
security rate-limit per-ip|5|10
security users user alice role|admin|operator
chassis cluster enabled|true|false
chassis cluster node edge priority|1|2
interfaces ge-0/0/0 unit 0 family inet filter input|one|two
interfaces ge-0/0/0 unit 1 vlan-id|10|20
interfaces ge-0/0/0 ether-options 802.3ad|ae0|ae1
routing-options router-id|192.0.2.1|192.0.2.2
routing-options static route 192.0.2.0/24 next-hop|198.51.100.1|198.51.100.2
protocols bfd profile fast receive-interval|10|20
protocols bfd peer 192.0.2.1 profile|slow|fast
protocols segment-routing locator|2001:db8:1::/48|2001:db8:2::/48
protocols segment-routing local-sid 2001:db8::1|end|end.dt6
protocols isis net|49.0001.0000.0000.0001.00|49.0001.0000.0000.0002.00
protocols ldp transport-address|192.0.2.1|192.0.2.2
protocols vrrp group 5 priority|90|100
protocols ospf router-id|192.0.2.1|192.0.2.2
protocols ospf3 area 0 interface ge-0/0/0 priority|10|0
protocols bgp rpki-cache|192.0.2.1:3323|192.0.2.2:3323
protocols bgp group edge import|one|two
protocols bgp group edge neighbor 192.0.2.1 peer-as|65001|65002
routing-instances blue route-distinguisher|65000:10|65000:20
forwarding-options nat64 udp-timeout|60|300
forwarding-options ipfix collector-port|4739|9999
class-of-service forwarding-class voice queue|1|7
class-of-service traffic-control-profile wan shaping-rate|1000000|2000000
class-of-service interfaces ge-0/0/0 output-traffic-control-profile|one|two
policy-options policy-statement export term a from protocol|ospf|bgp
policy-options policy-statement export term a then local-preference|100|200
policy-options policy-statement export term a then|accept|reject`
	for _, row := range strings.Split(changes, "\n") {
		v := strings.Split(row, "|")
		before := "set " + v[0] + " " + v[1]
		after := "set " + v[0] + " " + v[2]
		const other = "set system host-name edge"
		got, err := applyCandidateCommand(before+"\n"+other, after+"\n"+after)
		if err != nil || got != other+"\n"+after {
			t.Errorf("%s: %q %v", row, got, err)
		}
	}
}

func TestCandidatePreservesListsAndTermOrder(t *testing.T) {
	for _, base := range []string{"chassis cluster sync etcd endpoint", "protocols mpls interface", "routing-instances blue interface", "forwarding-options nat44 pool-address"} {
		a, b := "set "+base+" one", "set "+base+" two"
		got, err := applyCandidateCommand(a, b+"\n"+a)
		if err != nil || got != a+"\n"+b {
			t.Errorf("list %s: %q %v", base, got, err)
		}
	}
	const prefix = "set firewall family inet filter edge term "
	before := prefix + "web from destination-port 80\n" + prefix + "web then accept\n" + prefix + "default then discard"
	got, err := applyCandidateCommand(before, prefix+"web from destination-port 443")
	if err != nil || got != strings.Replace(before, "80", "443", 1) {
		t.Fatalf("reordered ACL: %q %v", got, err)
	}
}
