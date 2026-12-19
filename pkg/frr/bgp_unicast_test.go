package frr

import (
	"net/netip"
	"testing"
)

func TestUnicastSummarySeparatesAddressFamilies(t *testing.T) {
	summary, err := parseUnicastSummary([]byte(`{
		"ipv4Unicast":{"peers":{"192.0.2.1":{"state":"Established","pfxRcd":0}}},
		"ipv6Unicast":{"peers":{"192.0.2.1":{"state":"Established","pfxRcd":42}}},
		"l2VpnEvpn":{"peers":{"192.0.2.1":{"state":"Established","pfxRcd":99}}}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []uint32{0, 42} {
		peer := summary[i].Peers[netip.MustParseAddr("192.0.2.1")]
		if peer.State != "Established" || peer.Received == nil || *peer.Received != want {
			t.Fatalf("family %d: %+v", i, peer)
		}
	}
	for _, bad := range []string{"-1", "0.5", "4294967296", `"unknown"`} {
		if _, err := parseUnicastSummary([]byte(`{"ipv4Unicast":{"peers":{"192.0.2.1":{"pfxRcd":` + bad + `}}}}`)); err == nil {
			t.Errorf("accepted invalid pfxRcd: %s", bad)
		}
	}
}
