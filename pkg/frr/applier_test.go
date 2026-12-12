package frr

import (
	"strings"
	"testing"
)

func TestBGPSoftRefreshCommandsCoverVRFsAndIPv6(t *testing.T) {
	cfg := &Config{
		BGP:  &BGPConfig{ASN: 65000, IPv4Unicast: true, IPv6Unicast: true},
		VRFs: []VRFConfig{{Name: "BLUE", ASN: 65000}, {Name: "NOBGP"}},
	}
	got := strings.Join(bgpSoftRefreshCommands(cfg), "\n")
	want := strings.Join([]string{
		"clear bgp ipv4 unicast * soft",
		"clear bgp ipv6 unicast * soft",
		"clear bgp vrf BLUE ipv4 unicast * soft",
		"clear bgp vrf BLUE ipv6 unicast * soft",
	}, "\n")
	if got != want {
		t.Fatalf("bgpSoftRefreshCommands() =\n%s\nwant\n%s", got, want)
	}
	if cmds := bgpSoftRefreshCommands(&Config{}); len(cmds) != 0 {
		t.Fatalf("bgpSoftRefreshCommands() without BGP = %v, want none", cmds)
	}
}
