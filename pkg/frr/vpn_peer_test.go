package frr_test

import (
	"strings"
	"testing"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/config"
	"github.com/akam1o/arca-router/pkg/frr"
)

const vpnPeers = `set routing-options autonomous-system 65000
set routing-options router-id 192.0.2.1
set protocols bgp group CORE type internal
set protocols bgp group CORE family inet-vpn unicast
set protocols bgp group CORE family inet6-vpn unicast
set protocols bgp group CORE neighbor 192.0.2.3 peer-as 65000
set protocols bgp group CORE neighbor 192.0.2.3 local-address 192.0.2.1
set protocols bgp group WAN type external
set protocols bgp group WAN neighbor 198.51.100.2 peer-as 65001
`

func TestVPNFamilyIsolation(t *testing.T) {
	cfg, err := config.NewParser(strings.NewReader(vpnPeers)).Parse()
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	m := model.FromLegacyConfig(cfg)
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	other := m.Clone()
	other.Protocols.BGP.Groups["CORE"].VPNv6 = false
	if !engine.ComputeDiff(m, other).BGPChanged {
		t.Fatal("VPNv6 withdrawal missed")
	}
	round := m.Clone().ToLegacyConfig()
	if config.ToSetCommands(cfg) != config.ToSetCommands(round) {
		t.Fatal("lost VPN address families")
	}
	f, err := frr.GenerateFRRConfig(round)
	if err != nil {
		t.Fatal(err)
	}
	text, err := frr.GenerateFRRConfigFile(f)
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range []string{"ipv4", "ipv6"} {
		if !strings.Contains(text, "address-family "+family+" vpn\n  neighbor 192.0.2.3 activate\n  neighbor 192.0.2.3 send-community extended\n exit-address-family") {
			t.Fatal(text)
		}
	}
	if !strings.Contains(text, "no neighbor 192.0.2.3 activate") || strings.Count(text, "neighbor 198.51.100.2 activate") != 1 {
		t.Fatal(text)
	}
	for _, invalid := range []string{
		strings.Replace(vpnPeers, " local-address 192.0.2.1", " peer-as 65000", 1),
		vpnPeers + "set protocols bgp group CORE neighbor 192.0.2.4 peer-as 65000\nset protocols bgp group CORE neighbor 192.0.2.4 local-address 192.0.2.2\n",
		strings.Replace(vpnPeers, "type internal", "type external", 1),
		strings.Replace(vpnPeers, "peer-as 65000", "peer-as 65001", 1),
		vpnPeers + "set protocols bgp group WAN neighbor 192.0.2.3 peer-as 65001\n",
	} {
		bad, err := config.NewParser(strings.NewReader(invalid)).Parse()
		if err != nil {
			t.Fatal(err)
		}
		if bad.Validate() == nil || model.FromLegacyConfig(bad).Validate() == nil {
			t.Fatalf("accepted unsafe family combination:\n%s", invalid)
		}
	}
}

func TestVPNMemberNetworks(t *testing.T) {
	cfg, err := config.NewParser(strings.NewReader(vpnPeers + `set interfaces ge-0/0/1 unit 0 family inet address 10.10.1.1/24
set interfaces ge-0/0/1 unit 0 family inet6 address 2001:db8:10::1/64
set interfaces ge-0/0/2 unit 0 family inet address 10.99.1.1/24
set routing-instances BLUE instance-type vrf
set routing-instances BLUE route-distinguisher 65000:1
set routing-instances BLUE vrf-target target:65000:100
set routing-instances BLUE interface ge-0/0/1
`)).Parse()
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, v6 := range []bool{true, false} {
		cfg.Protocols.BGP.Groups["CORE"].VPNv6 = v6
		f, err := frr.GenerateFRRConfig(cfg)
		if err != nil {
			t.Fatal(err)
		}
		text, err := frr.GenerateFRRConfigFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text, "network 10.10.1.0/24") ||
			strings.Contains(text, "network 2001:db8:10::/64") != v6 ||
			strings.Contains(text, "nexthop vpn export ::ffff:192.0.2.1") != v6 ||
			strings.Contains(text, "network 10.99.1.0/24") ||
			!strings.Contains(text, "rt vpn export 65000:100") {
			t.Fatal(text)
		}
	}
}
