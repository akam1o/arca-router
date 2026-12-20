package model

import (
	"strings"
	"testing"
)

func TestStaticRouteMonitoringValidation(t *testing.T) {
	for _, tt := range []struct {
		route  StaticRoute
		reason string
	}{
		{StaticRoute{}, "prefix"},
		{StaticRoute{Prefix: "::/0", NextHop: "x"}, "next-hop"},
		{StaticRoute{Prefix: "::/0", NextHop: "192.0.2.1"}, "family"},
		{StaticRoute{Prefix: "::/0", NextHop: "2001:db8::1", BFD: true, BFDProfile: "missing"}, "missing"},
		{StaticRoute{Prefix: "::/0", NextHop: "2001:db8::1", BFD: true, BFDSource: "bad"}, "source"},
		{StaticRoute{Prefix: "::/0", NextHop: "2001:db8::1", BFD: true, BFDSource: "192.0.2.1"}, "family"},
		{StaticRoute{Prefix: "::/0", NextHop: "2001:db8::1", BFDMultihop: true}, "enabled"},
		{StaticRoute{Prefix: "::/0", NextHop: "2001:db8::1", BFD: true, Distance: 1}, "distance"},
		{StaticRoute{Prefix: "::/0", NextHop: "2001:db8::1", BFD: true, BFDMultihop: true, BFDSource: "2001:db8::2"}, ""},
	} {
		cfg := NewRouterConfig()
		cfg.Routing = &RoutingConfig{RouterID: "192.0.2.1", StaticRoutes: []*StaticRoute{&tt.route}}
		err := cfg.Validate()
		if (err == nil) != (tt.reason == "") || err != nil && !strings.Contains(err.Error(), tt.reason) {
			t.Errorf("%+v: %v", tt.route, err)
		}
	}
}

func TestBFDPeerValidationBoundaries(t *testing.T) {
	for _, peer := range []*BFDPeer{nil, {LocalAddress: "bad"}, {VRF: "missing"}, {Profile: "missing"}, {Multihop: true, EchoMode: true}, {Multihop: true, Profile: "echo"}, {ReceiveInterval: 9}, {TransmitInterval: 60001}, {DetectMultiplier: 1}} {
		cfg := NewRouterConfig()
		cfg.Protocols = &ProtocolsConfig{BFD: &BFDConfig{Profiles: map[string]*BFDProfile{"echo": {EchoMode: true}}, Peers: map[string]*BFDPeer{"192.0.2.2": peer}}}
		if err := cfg.Validate(); err == nil || !strings.Contains(strings.ToLower(err.Error()), "bfd") {
			t.Errorf("peer %+v: %v", peer, err)
		}
	}
	for _, profile := range []*BFDProfile{nil, {DetectMultiplier: 256}, {TransmitInterval: -1}, {ReceiveInterval: 60001}} {
		cfg := NewRouterConfig()
		cfg.Protocols = &ProtocolsConfig{BFD: &BFDConfig{Profiles: map[string]*BFDProfile{"fast": profile}}}
		if err := cfg.Validate(); err == nil {
			t.Errorf("invalid profile %+v accepted", profile)
		}
	}
}

func TestRoutingProtocolInvalidEntries(t *testing.T) {
	for _, group := range []*VRRPGroup{nil, {VirtualAddress: "bad"}, {AdvertisementIntervalMS: 11}, {Priority: 255}} {
		cfg := NewRouterConfig()
		cfg.Protocols = &ProtocolsConfig{VRRP: &VRRPConfig{Groups: map[string]*VRRPGroup{"1": group}}}
		if err := cfg.Validate(); err == nil {
			t.Errorf("accepted VRRP %+v", group)
		}
	}
	for _, vni := range []*EVPNVNI{nil, {VNI: 2, Type: "l2", BridgeDomain: "b"}, {Type: "l2"}, {Type: "l2", BridgeDomain: "b", RoutingInstance: "red"},
		{Type: "l3", RoutingInstance: "red", BridgeDomain: "b"}, {Type: "l3", RoutingInstance: "red", VLANID: 10}, {Type: "l3", RoutingInstance: "red"},
		{Type: "l2", BridgeDomain: "b", VLANID: 4095}, {Type: "l2", BridgeDomain: "b", RouteDistinguisher: "bad"},
		{Type: "l2", BridgeDomain: "b", VRFTargetImport: []string{"bad"}}, {Type: "l2", BridgeDomain: "b", VRFTargetExport: []string{"bad"}},
		{Type: "l2", BridgeDomain: "b", SourceAddress: "invalid"}, {Type: "l2", BridgeDomain: "b", AccessInterface: "missing"},
	} {
		cfg := NewRouterConfig()
		cfg.Protocols = &ProtocolsConfig{EVPN: &EVPNConfig{VNIs: map[int]*EVPNVNI{1: vni}}}
		if err := cfg.Validate(); err == nil {
			t.Errorf("accepted VNI %+v", vni)
		}
	}
}

func TestPolicyTermValidationBoundaries(t *testing.T) {
	for _, term := range []*PolicyTerm{nil, {}, {Name: "a", From: &PolicyMatchConditions{PrefixLists: []string{" "}}},
		{Name: "a", From: &PolicyMatchConditions{Protocol: "invalid"}},
		{Name: "a", From: &PolicyMatchConditions{Neighbor: "invalid"}},
		{Name: "a", Then: &PolicyActions{Community: "invalid"}},
		{Name: "a", Then: &PolicyActions{Community: "65536:1"}},
	} {
		cfg := NewRouterConfig()
		cfg.Policy = &PolicyConfig{PolicyStatements: map[string]*PolicyStatement{"export": {Terms: []*PolicyTerm{term}}}}
		if err := cfg.Validate(); err == nil {
			t.Errorf("accepted term %+v", term)
		}
	}
}
