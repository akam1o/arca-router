package frr

import (
	"net/netip"
	"testing"
)

func TestTrackedPathRequiresPositiveEvidence(t *testing.T) {
	peer := netip.MustParseAddr("2001:db8::1")
	for _, tc := range []struct {
		data        string
		up, unknown bool
	}{
		{`[{"peer":"2001:db8::1","status":"up"}]`, true, false},
		{`[{"peer":"2001:db8::1","status":"down"}]`, false, false},
		{`[{"peer":"2001:db8::1","status":"down","vrf":"blue"}]`, false, true},
		{`[{"peer":"2001:db8::1","status":"down"},{"peer":"2001:db8::1","status":"up"}]`, false, true},
		{`[]`, false, true}, {`invalid`, false, true},
	} {
		if up, err := bfdPathState([]byte(tc.data), peer); up != tc.up || (err != nil) != tc.unknown {
			t.Errorf("%s: up=%v err=%v", tc.data, up, err)
		}
	}
	for _, tc := range []struct {
		data        string
		up, unknown bool
	}{
		{`[{"dst":"default","gateway":"fe80::1"}]`, true, false},
		{`[{"dst":"default","type":"blackhole"}]`, false, false},
		{`[{"dst":"default","flags":["linkdown"]}]`, false, false},
		{`[]`, false, false}, {`null`, false, true}, {`[{}]`, false, true},
	} {
		if up, err := usableRoute([]byte(tc.data)); up != tc.up || (err != nil) != tc.unknown {
			t.Errorf("%s: up=%v err=%v", tc.data, up, err)
		}
	}
}
