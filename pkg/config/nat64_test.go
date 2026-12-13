package config

import (
	"strings"
	"testing"
)

func TestNAT64Validation(t *testing.T) {
	const text = `set interfaces ge-0/0/0 unit 0 family inet6 address 2001:db8:64::1/64
set interfaces ge-0/0/1 unit 0 family inet address 198.51.100.1/24
set forwarding-options nat64 inside-interface ge-0/0/0
set forwarding-options nat64 outside-interface ge-0/0/1
set forwarding-options nat64 pool-address 198.51.100.10
set forwarding-options nat64 udp-timeout 8
`
	c, err := NewParser(strings.NewReader(text)).Parse()
	if err != nil {
		t.Fatal(err)
	}
	if err = c.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, change := range [][2]string{
		{"inet6 address 2001:db8:64::1/64", "inet address 10.0.0.1/24"},
		{"198.51.100.10", "198.51.100.255"},
		{"198.51.100.10", "203.0.113.1"},
		{"198.51.100.10", "2001:db8::10"},
		{"udp-timeout 8", "udp-timeout 0"},
		{"udp-timeout 8", "session-limit 100"},
	} {
		bad, e := NewParser(strings.NewReader(strings.Replace(text, change[0], change[1], 1))).Parse()
		if e == nil && bad.Validate() == nil {
			t.Errorf("accepted %s", change[1])
		}
	}
	c.NAT44 = &NAT44{Inside: "ge-0/0/2", Outside: "ge-0/0/1", Pool: []string{"198.51.100.11"}}
	if c.ValidateNAT64() == nil {
		t.Fatal("accepted shared outside interface")
	}
}
