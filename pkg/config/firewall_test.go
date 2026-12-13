package config

import (
	"strings"
	"testing"
)

func TestRejectInvalidEthernet(t *testing.T) {
	for _, text := range []string{
		"set interfaces ae0 aggregated-ether-options lacp auto",
		"set interfaces ge-0/0/1 unit 7 family inet address 192.0.2.1/24\nset routing-instances BLUE interface ge-0/0/1.7",
		"set interfaces ge-0/0/1 unit 7 vlan-id 20\nset interfaces ge-0/0/1 unit 7 family inet address 192.0.2.1/24\nset routing-instances BLUE interface ge-0/0/1.20",
		"set interfaces ge-0/0/1 unit 7 vlan-id 20\nset interfaces ge-0/0/1 unit 7 family inet address 192.0.2.1/24\nset routing-instances BLUE interface ge-0/0/1.7\nset routing-instances RED interface ge-0/0/1.7",
		"set interfaces ge-0/0/1 ether-options 802.3ad ae0",
		"set interfaces ae0 aggregated-ether-options lacp active",
		"set interfaces ge-0/0/1 unit 1 vlan-id 4095",
		"set interfaces ge-0/0/1 unit 0 family inet address 192.0.2.1/24\nset interfaces ge-0/0/1 unit 0 family inet filter input missing",
		"set firewall family inet filter F term allow from protocol tcp",
		"set firewall family inet filter F term allow from destination-port 443\nset firewall family inet filter F term allow then accept",
		"set firewall family inet6 filter F term allow from source-address 192.0.2.0/24\nset firewall family inet6 filter F term allow then accept",
		"set firewall family inet filter F term allow then permit",
		"set interfaces ge-0/0/1 unit 1 vlan-id 20\nset interfaces ge-0/0/1 unit 1 family inet address 192.0.2.1/24\nset interfaces ge-0/0/1 unit 2 vlan-id 20\nset interfaces ge-0/0/1 unit 2 family inet address 198.51.100.1/24",
	} {
		c, err := NewParser(strings.NewReader(text)).Parse()
		if err == nil && c.Validate() == nil {
			t.Errorf("accepted %s", text)
		}
	}
}
