package config

import (
	"strings"
	"testing"
)

func TestProtocolValidationBoundaries(t *testing.T) {
	for _, tc := range []struct{ stmt, reason string }{
		{"bfd profile fast detect-multiplier 1", "detect-multiplier"},
		{"bfd peer 192.0.2.1 receive-interval 9", "receive-interval"},
		{"bfd peer 192.0.2.1 transmit-interval 60001", "transmit-interval"},
		{"bfd peer invalid shutdown", "address"},
		{"bfd peer 192.0.2.1 local-address invalid", "local-address"},
		{"bfd peer 192.0.2.1 vrf missing", "missing"},
		{"bfd peer 192.0.2.1 profile absent", "absent"},
		{"bfd peer 192.0.2.1 multihop\nset protocols bfd peer 192.0.2.1 echo-mode", "multihop"},
		{"vrrp group 256 interface ge-0/0/0", "group"},
		{"vrrp group 10 virtual-address invalid", "virtual address"},
		{"vrrp group 10 priority 255", "priority"},
		{"evpn vni 16777216 type l2", "vni"},
		{"evpn vni 1 type unknown", "type"},
		{"evpn vni 10 type l3", "routing-instance"},
	} {
		text := "set protocols " + tc.stmt
		if strings.HasPrefix(tc.stmt, "vrrp group 10") {
			text += "\nset protocols vrrp group 10 interface ge-0/0/0"
		}
		cfg, err := NewParser(strings.NewReader(text)).Parse()
		if err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		if err := cfg.Validate(); err == nil || !strings.Contains(strings.ToLower(err.Error()), tc.reason) {
			t.Errorf("%s: %v", tc.stmt, err)
		}
	}
}

func TestEVPNGatewayIsolation(t *testing.T) {
	l2 := EVPNVNI{Type: "l2", AccessInterface: "ge-0/0/0", RoutingInstance: "blue", SourceInterface: "lo0", SourceAddress: "192.0.2.1", GatewayAddress: "10.0.0.1/24", GatewayAddressV6: "2001:db8::1/64"}
	l3 := EVPNVNI{Type: "l3", RoutingInstance: "blue", SourceInterface: "lo0", SourceAddress: "192.0.2.1"}
	for _, tt := range []struct{ v4, v6, problem string }{
		{"10.0.1.1/24", "2001:db8:1::1/64", ""},
		{"10.0.0.129/25", "2001:db8:1::1/64", "overlapping gateway"},
		{"10.0.1.1/24", "2001:db8::2/64", "overlapping IPv6"},
		{"10.0.1.1/24", "2001:db8:1::/64", "canonical IPv6"},
		{"10.0.1.255/24", "", "usable IPv4"},
	} {
		other := l2
		other.AccessInterface = "ge-0/0/1"
		other.GatewayAddress, other.GatewayAddressV6 = tt.v4, tt.v6
		e := EVPNConfig{VNIs: map[int]*EVPNVNI{1: &l2, 2: &other, 3: &l3}}
		err := e.ValidateGateways()
		if (err == nil) != (tt.problem == "") || err != nil && !strings.Contains(err.Error(), tt.problem) {
			t.Errorf("%+v: %v", tt, err)
		}
	}
	e := EVPNConfig{VNIs: map[int]*EVPNVNI{1: &l2}}
	if err := e.ValidateGateways(); err == nil {
		t.Fatal("accepted missing L3 VNI")
	}
	e.VNIs[3] = &l3
	l2.RemoteVTEP = "192.0.2.2"
	if err := e.ValidateGateways(); err == nil {
		t.Fatal("accepted static remote VTEP")
	}
}

func TestRejectInvalidServiceEndpoints(t *testing.T) {
	for _, s := range []*SystemServicesConfig{
		{WebUI: &WebUIConfig{Port: -1}}, {WebUI: &WebUIConfig{ListenAddress: "invalid"}},
		{Prometheus: &PrometheusConfig{Port: 65536}}, {Prometheus: &PrometheusConfig{ListenAddress: "bad"}},
		{SNMP: &SNMPConfig{Port: 65536}}, {SNMP: &SNMPConfig{ListenAddress: "bad"}},
	} {
		cfg := Config{System: &SystemConfig{Services: s}}
		if err := cfg.Validate(); err == nil {
			t.Errorf("accepted %+v", s)
		}
	}
	for _, node := range []*ClusterNode{nil, {Address: "invalid"}, {Priority: 256}} {
		cfg := Config{Chassis: &ChassisConfig{Cluster: &ClusterConfig{Nodes: map[string]*ClusterNode{"primary": node}}}}
		if err := cfg.Validate(); err == nil {
			t.Errorf("accepted node %+v", node)
		}
	}
}

func TestStaticRouteFamilyAndBFDConstraints(t *testing.T) {
	for _, r := range []*StaticRoute{nil, {}, {Prefix: "192.0.2.0/24"},
		{Prefix: "192.0.2.0/24", NextHop: "2001:db8::1"}, {Prefix: "2001:db8::/64", NextHop: "192.0.2.1"},
		{Prefix: "192.0.2.0/24", NextHop: "198.51.100.1", BFD: true, BFDSource: "invalid"},
		{Prefix: "192.0.2.0/24", NextHop: "198.51.100.1", BFD: true, BFDSource: "2001:db8::1"},
		{Prefix: "192.0.2.0/24", NextHop: "198.51.100.1", BFDMultihop: true},
	} {
		ro := RoutingOptions{StaticRoutes: []*StaticRoute{r}}
		if err := ro.Validate(); err == nil {
			t.Errorf("accepted route %+v", r)
		}
	}
}

func TestPolicyInvalidReferencesAndValues(t *testing.T) {
	for _, term := range []*PolicyTerm{nil, {}, {Name: "a", From: &PolicyMatchConditions{PrefixLists: []string{" "}}},
		{Name: "a", From: &PolicyMatchConditions{Protocol: "invalid"}},
		{Name: "a", From: &PolicyMatchConditions{Neighbor: "bad"}},
		{Name: "a", From: &PolicyMatchConditions{ASPath: "["}},
		{Name: "a", Then: &PolicyActions{Community: "65536:1"}},
	} {
		po := PolicyOptions{PolicyStatements: map[string]*PolicyStatement{"export": {Terms: []*PolicyTerm{term}}}}
		if err := po.Validate(); err == nil {
			t.Errorf("accepted term %+v", term)
		}
	}
}
