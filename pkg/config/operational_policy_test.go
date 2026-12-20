package config

import (
	"strings"
	"testing"
)

func TestRetentionInputAndReduction(t *testing.T) {
	for raw, want := range map[string]int{"0": 0, "1": 1, "10000": 10000} {
		if n, err := ParseMaxConfigurations(raw); err != nil || n != want {
			t.Errorf("%q: %d, %v", raw, n, err)
		}
	}
	for _, raw := range []string{"", "-1", "10001", "65536", "1.5", " 1"} {
		if _, err := ParseMaxConfigurations(raw); err == nil {
			t.Errorf("accepted invalid retention %q", raw)
		}
	}
	for _, tc := range []struct {
		old, next int
		reduced   bool
	}{{0, 0, false}, {0, 10000, true}, {1, 0, false}, {100, 100, false}, {100, 99, true}, {1, 2, false}} {
		if RetentionReduced(tc.old, tc.next) != tc.reduced {
			t.Errorf("wrong warning for %d -> %d", tc.old, tc.next)
		}
	}
}

func TestCoreProtocolSetRoundTrip(t *testing.T) {
	const input = `set interfaces ge-0/0/0 unit 0 family inet address 192.0.2.1/24
set interfaces lo0 unit 0 family inet address 192.0.2.9/32
set protocols isis net 49.0001.0000.0000.0001.00
set protocols isis interface ge-0/0/0
set protocols isis interface lo0 passive
set protocols mpls interface ge-0/0/0
set protocols ldp transport-address 192.0.2.9
set protocols ldp interface ge-0/0/0
`
	parse := func(text string) *Config {
		t.Helper()
		cfg, err := NewParser(strings.NewReader(text)).Parse()
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	cfg := parse(input)
	if err := cfg.ValidateCore(); err != nil {
		t.Fatal(err)
	}
	text, err := ToSetCommandsWithError(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(input), "\n") {
		if strings.HasPrefix(line, "set protocols") && !strings.Contains(text, line+"\n") {
			t.Errorf("lost %s", line)
		}
	}
	if err := parse(text).ValidateCore(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ from, to, want string }{
		{"0001.00\n", "0000.00\n", "nonzero system ID"},
		{"lo0 passive", "ge-0/0/0 passive", "duplicate isis"},
		{"transport-address 192.0.2.9", "transport-address 192.0.2.99", "must be local"},
		{"set protocols mpls interface ge-0/0/0\n", "", "requires protocols mpls"},
	} {
		bad := parse(strings.Replace(input, tc.from, tc.to, 1))
		if err := bad.ValidateCore(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("want %q, got %v", tc.want, err)
		}
	}
}

func TestOriginValidationPolicyScope(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:3323", "192.0.2.1:65535"} {
		if _, err := ParseRPKICache(addr); err != nil {
			t.Error(err)
		}
	}
	for _, addr := range []string{"0.0.0.0:1", "224.0.0.1:1", "127.0.0.1:0", "[::1]:3323", "bad"} {
		if _, err := ParseRPKICache(addr); err == nil {
			t.Errorf("accepted %s", addr)
		}
	}
	match := &PolicyMatchConditions{ValidationState: "valid"}
	group := &BGPGroup{Import: "origin"}
	bgp := &BGPConfig{Groups: map[string]*BGPGroup{"edge": group}}
	cfg := &Config{
		Protocols: &ProtocolConfig{BGP: bgp},
		PolicyOptions: &PolicyOptions{PolicyStatements: map[string]*PolicyStatement{
			"origin": {Terms: []*PolicyTerm{{Name: "check", From: match}}},
		}},
	}
	if err := cfg.ValidateRPKI(); err == nil {
		t.Fatal("accepted origin match without cache")
	}
	bgp.RPKICache = "127.0.0.1:3323"
	for _, state := range []string{"valid", "invalid", "unknown"} {
		match.ValidationState = state
		if err := cfg.ValidateRPKI(); err != nil {
			t.Error(err)
		}
	}
	match.ValidationState = "notfound"
	if err := cfg.ValidateRPKI(); err == nil {
		t.Fatal("accepted FRR spelling in router configuration")
	}
	match.ValidationState = "invalid"
	group.Export = "origin"
	if err := cfg.ValidateRPKI(); err == nil {
		t.Fatal("accepted origin match on export")
	}
	group.Export = ""
	cfg.RoutingInstances = map[string]*RoutingInstance{"blue": {VRFImport: []string{"origin"}}}
	if err := cfg.ValidateRPKI(); err == nil {
		t.Fatal("accepted origin match on VRF import")
	}
}
