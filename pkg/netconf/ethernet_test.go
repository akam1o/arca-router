package netconf

import (
	"strings"
	"testing"

	"github.com/akam1o/arca-router/pkg/config"
)

func TestEthernetXMLRoundTrip(t *testing.T) {
	original, err := config.NewParser(strings.NewReader(`
set interfaces ge-0/0/1 ether-options 802.3ad ae1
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
}
