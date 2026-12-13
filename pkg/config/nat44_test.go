package config

import (
	"reflect"
	"strings"
	"testing"
)

func TestNAT44Configuration(t *testing.T) {
	const text = `set interfaces ge-0/0/0 unit 0 family inet address 10.0.0.1/24
set interfaces ge-0/0/1 unit 0 family inet address 198.51.100.1/24
set forwarding-options nat44 inside-interface ge-0/0/0
set forwarding-options nat44 outside-interface ge-0/0/1
set forwarding-options nat44 pool-address 198.51.100.10
set forwarding-options nat44 pool-address 198.51.100.11
set forwarding-options nat44 session-limit 256
set forwarding-options nat44 udp-timeout 10
`
	c, err := NewParser(strings.NewReader(text)).Parse()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	round, err := NewParser(strings.NewReader(ToSetCommands(c))).Parse()
	if err != nil || !reflect.DeepEqual(round.NAT44, c.NAT44) {
		t.Fatalf("round trip: %v %v", round, err)
	}
	for _, bad := range []string{"198.51.100.0", "198.51.100.1", "198.51.100.255", "203.0.113.10", "10.0.0.2", "::1", "224.0.0.1"} {
		round.NAT44 = c.NAT44.Clone()
		round.NAT44.Pool[0] = bad
		if round.Validate() == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if c.NAT44.Pool[0] != "198.51.100.10" {
		t.Fatal("clone mutated original pool")
	}
	for _, change := range [][2]string{{"outside-interface ge-0/0/1", "outside-interface ge-0/0/0"}, {"session-limit 256", "session-limit 0"}, {"udp-timeout 10", "udp-timeout 86401"}} {
		bad, err := NewParser(strings.NewReader(strings.Replace(text, change[0], change[1], 1))).Parse()
		if err == nil && bad.Validate() == nil {
			t.Errorf("accepted %s", change[1])
		}
	}
}
