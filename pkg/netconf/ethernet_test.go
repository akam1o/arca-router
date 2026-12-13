package netconf

import (
	"strings"
	"testing"

	"github.com/akam1o/arca-router/pkg/config"
)

func TestEthernetXMLRoundTrip(t *testing.T) {
	original, err := config.NewParser(strings.NewReader(`
set interfaces ge-0/0/1 ether-options 802.3ad ae1
set interfaces ge-0/0/2 unit 0 family inet address 192.0.2.1/24
set forwarding-options ipfix interface ge-0/0/2
set interfaces ge-0/0/3 unit 0 family inet6 address 2001:db8:3::1/64
set forwarding-options ipfix interface ge-0/0/3 family inet6
set forwarding-options ipfix source-address 192.0.2.1
set forwarding-options ipfix collector-address 192.0.2.2
set forwarding-options ipfix collector-port 4740
set interfaces ge-0/0/4 unit 0 family inet address 10.0.0.1/24
set forwarding-options nat44 inside-interface ge-0/0/4
set forwarding-options nat44 outside-interface ge-0/0/2
set forwarding-options nat44 pool-address 192.0.2.10
set forwarding-options nat44 pool-address 192.0.2.11
set forwarding-options nat44 udp-timeout 60
set forwarding-options nat44 session-limit 128
set interfaces ge-0/0/5 unit 0 family inet address 198.51.100.1/24
set forwarding-options nat64 inside-interface ge-0/0/3
set forwarding-options nat64 outside-interface ge-0/0/5
set forwarding-options nat64 pool-address 198.51.100.10
set forwarding-options nat64 udp-timeout 60
set class-of-service traffic-control-profile WAN policing-rate 1000000
set class-of-service traffic-control-profile WAN burst-size 16000
set class-of-service traffic-control-profile WAN mark-dscp 0
set class-of-service interfaces ge-0/0/2 output-traffic-control-profile WAN
set class-of-service traffic-control-profile EDGE scheduler-map linux-htb
set class-of-service traffic-control-profile EDGE shaping-rate 4000000
set class-of-service traffic-control-profile EDGE priority-rate 1600000
set class-of-service traffic-control-profile EDGE default-rate 1200000
set class-of-service traffic-control-profile EDGE priority-dscp 26
set class-of-service interfaces ge-0/0/3 output-traffic-control-profile EDGE
set interfaces ae1 aggregated-ether-options lacp passive
set routing-instances BLUE instance-type vrf
set routing-instances BLUE interface ae1.10
set interfaces ae1 unit 10 vlan-id 101
set interfaces ae1 unit 10 family inet6 address 2001:db8::1/64
set interfaces ae1 unit 10 family inet6 filter output CLIENT
set firewall family inet6 filter CLIENT term web from destination-address 2001:db8:1::/64
set firewall family inet6 filter CLIENT term web from protocol tcp
set firewall family inet6 filter CLIENT term web from destination-port 443
set firewall family inet6 filter CLIENT term web then accept
set firewall family inet6 filter CLIENT term default then discard
`)).Parse()
	if err != nil {
		t.Fatal(err)
	}
	data, err := ConfigToXML(original, nil)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := XMLToConfig(data, DefaultOpMerge)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ApplyConfigEdit(config.NewConfig(), parsed, DefaultOpMerge)
	if err != nil {
		t.Fatal(err)
	}
	if config.ToSetCommands(original) != config.ToSetCommands(got) {
		t.Fatalf("lost Ethernet configuration: %s", config.ToSetCommands(got))
	}
	if err := got.Validate(); err != nil {
		t.Fatal(err)
	}
	edit, err := XMLToConfig([]byte(`<config><class-of-service xmlns="`+ArcaConfigNS+`"><traffic-control-profiles><traffic-control-profile><name>EDGE</name><priority-dscp>0</priority-dscp></traffic-control-profile></traffic-control-profiles></class-of-service></config>`), DefaultOpMerge)
	if err != nil {
		t.Fatal(err)
	}
	changed, err := ApplyConfigEdit(got, edit, DefaultOpMerge)
	if err != nil {
		t.Fatal(err)
	}
	if err := changed.Validate(); err != nil {
		t.Fatal(err)
	}
	edge := changed.ClassOfService.TrafficControlProfiles["EDGE"]
	if edge.PriorityDSCP != "0" || edge.PriorityRate != 1600000 || edge.DefaultRate != 1200000 || got.ClassOfService.TrafficControlProfiles["EDGE"].PriorityDSCP != "26" {
		t.Fatalf("partial merge changed unrelated fields: %+v", edge)
	}
}

func TestNAT44PartialMerge(t *testing.T) {
	original := config.NewConfig()
	original.NAT44 = &config.NAT44{Inside: "ge-0/0/0", Outside: "ge-0/0/1", Pool: []string{"192.0.2.10"}, Sessions: 128}
	parse := func(leaves string) (*config.Config, error) {
		return XMLToConfig([]byte(`<config><forwarding-options xmlns="`+ArcaConfigNS+`"><nat44>`+leaves+`</nat44></forwarding-options></config>`), DefaultOpMerge)
	}
	edit, err := parse("<udp-timeout>10</udp-timeout><pool-address>192.0.2.11</pool-address>")
	if err != nil {
		t.Fatal(err)
	}
	merged, err := ApplyConfigEdit(original, edit, DefaultOpMerge)
	if err != nil {
		t.Fatal(err)
	}
	n := merged.NAT44
	if n.Sessions != 128 || n.UDPTimeout != 10 || len(n.Pool) != 2 || n.Pool[0] != "192.0.2.10" || n.Pool[1] != "192.0.2.11" || original.NAT44.UDPTimeout != 0 || len(original.NAT44.Pool) != 1 {
		t.Fatalf("original=%+v merged=%+v", original.NAT44, n)
	}
	for _, invalid := range []string{"<session-limit>0</session-limit>", "<udp-timeout>86401</udp-timeout>"} {
		if _, err := parse(invalid); err == nil {
			t.Fatalf("accepted %s", invalid)
		}
	}
}

func TestIPFIXPartialMerge(t *testing.T) {
	original := config.NewConfig()
	original.IPFIX = &config.IPFIX{Source: "192.0.2.1", Collector: "192.0.2.2", Interfaces: map[string]string{"ge-0/0/0": "inet"}, Port: 4740}
	parse := func(leaf string) (*config.Config, error) {
		return XMLToConfig([]byte(`<config><forwarding-options xmlns="`+ArcaConfigNS+`"><ipfix>`+leaf+`</ipfix></forwarding-options></config>`), DefaultOpMerge)
	}
	edit, err := parse("<collector-address>192.0.2.3</collector-address><observation><name>ge-0/0/1</name><family>dual</family></observation>")
	if err != nil {
		t.Fatal(err)
	}
	merged, err := ApplyConfigEdit(original, edit, DefaultOpMerge)
	if err != nil {
		t.Fatal(err)
	}
	if len(original.IPFIX.Interfaces) != 1 || merged.IPFIX.Interfaces["ge-0/0/1"] != "dual" || merged.IPFIX.Interfaces["ge-0/0/0"] != "inet" || original.IPFIX.Collector != "192.0.2.2" || merged.IPFIX.Collector != "192.0.2.3" || merged.IPFIX.Port != 4740 {
		t.Fatalf("original=%+v merged=%+v", original.IPFIX, merged.IPFIX)
	}
	if _, err := parse("<collector-port>0</collector-port>"); err == nil {
		t.Fatal("accepted port zero")
	}
}
