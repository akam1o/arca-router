package frr

import (
	"strings"
	"testing"
)

func TestParseFRRVersion(t *testing.T) {
	output := "% Can't open configuration file /etc/frr/vtysh.conf due to 'Permission denied'.\n" +
		"FRRouting 10.3 (router01) on Linux(6.12.121+deb13-amd64).\n"
	version, err := ParseFRRVersion(output)
	if err != nil {
		t.Fatalf("ParseFRRVersion() error = %v", err)
	}
	if version != (FRRVersion{Major: 10, Minor: 3}) {
		t.Fatalf("ParseFRRVersion() = %v, want 10.3", version)
	}
	if !version.SupportsTransactionalBackend() {
		t.Fatal("FRR 10.3 SupportsTransactionalBackend() = false, want true")
	}
	if !(FRRVersion{Major: 9, Minor: 1}).SupportsTransactionalBackend() {
		t.Fatal("FRR 9.1 SupportsTransactionalBackend() = false, want true")
	}
	if (FRRVersion{Major: 8, Minor: 4}).SupportsTransactionalBackend() {
		t.Fatal("FRR 8.4 SupportsTransactionalBackend() = true, want false")
	}
	if _, err := ParseFRRVersion("vtysh: command not found"); err == nil {
		t.Fatal("ParseFRRVersion() error = nil for output without version")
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
