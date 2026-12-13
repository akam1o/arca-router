package frr

import (
	"net/netip"
	"strings"
	"testing"
)

func TestReadOriginState(t *testing.T) {
	const table = `{"prefixes":[
	{"prefix":"203.0.112.0","prefixLenMin":23,"prefixLenMax":24,"asn":65002},
	{"prefix":"203.0.113.0","prefixLenMin":24,"prefixLenMax":26,"asn":65003},
	{"prefix":"2001:db8::","prefixLenMin":32,"prefixLenMax":48,"asn":65002}
	],"ipv4PrefixCount":2,"ipv6PrefixCount":1}`
	for prefix, want := range map[string]string{
		"203.0.113.0/24": "valid", "203.0.113.0/25": "invalid", "203.0.112.0/26": "invalid",
		"203.0.112.0/22": "unknown", "2001:db8:1::/48": "valid", "2001:db8:1::/64": "invalid",
	} {
		got, err := readOriginState(strings.NewReader(table), netip.MustParsePrefix(prefix), 65002)
		if err != nil || got != want {
			t.Errorf("%s: got %q %v, want %q", prefix, got, err, want)
		}
	}
	for _, bad := range []string{`{}`, `{"error":"not connected"}`, `{"prefixes":[{}]}`, table[:len(table)-1]} {
		if _, err := readOriginState(strings.NewReader(bad), netip.MustParsePrefix("203.0.113.0/24"), 65002); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}
