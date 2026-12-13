package frr

import (
	"strings"
	"testing"
)

func TestRPKICacheSyntax(t *testing.T) {
	const canonical = "!\nrpki\n rpki cache tcp 192.0.2.1 3323 preference 1\nexit\n!\n"
	const legacy = "!\nrpki\n rpki cache 192.0.2.1 3323 preference 1\nexit\n!\n"
	for version, want := range map[string]string{
		"FRRouting 8.4.4 (router) on Linux":       legacy,
		"FRRouting 10.3 (router) on Linux":        canonical,
		"FRRouting 10.3 (router) on Linux(8.4.4)": canonical,
	} {
		if got := adaptRPKICacheSyntax(canonical, version); got != want {
			t.Errorf("%s: %q", version, got)
		}
	}
}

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
