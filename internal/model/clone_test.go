package model

import (
	"reflect"
	"testing"
)

func TestCandidateEditsLeaveRunningConfigIntact(t *testing.T) {
	// Construct the reference separately: cloning it would hide shared pointers.
	for _, tc := range []struct {
		name  string
		build func() *RouterConfig
		edit  func(*RouterConfig)
	}{
		{"management", func() *RouterConfig {
			return &RouterConfig{
				System: &SystemConfig{Services: &SystemServicesConfig{
					WebUI: &WebUIConfig{Port: 443}, Prometheus: &PrometheusConfig{Port: 9090}, SNMP: &SNMPConfig{Port: 161},
				}},
				Chassis: &ChassisConfig{Cluster: &ClusterConfig{
					Nodes: map[string]*ClusterNode{"a": {Priority: 10}, "b": nil},
					Sync:  &ClusterSyncConfig{Etcd: &EtcdSyncConfig{Endpoints: []string{"localhost:2379"}}},
				}},
				Security: &SecurityConfig{
					Users:     map[string]*UserConfig{"operator": {Role: "admin"}, "removed": nil},
					NETCONF:   &NETCONFSecurityConfig{SSH: &NETCONFSSHConfig{Enabled: true, EnabledSet: true}},
					RateLimit: &RateLimitConfig{PerUser: 10},
				},
			}
		}, func(c *RouterConfig) {
			c.System.Services.WebUI.Port++
			c.System.Services.Prometheus.Port++
			c.System.Services.SNMP.Port++
			c.Chassis.Cluster.Nodes["a"].Priority++
			delete(c.Chassis.Cluster.Nodes, "b")
			c.Chassis.Cluster.Sync.Etcd.Endpoints[0] = "localhost:2381"
			c.Security.Users["operator"].Role = "viewer"
			c.Security.NETCONF.SSH.Enabled = false
			c.Security.RateLimit.PerUser++
		}},
		{"protocols", func() *RouterConfig {
			priority := 0
			return &RouterConfig{Protocols: &ProtocolsConfig{
				BFD: &BFDConfig{
					Profiles: map[string]*BFDProfile{"fast": {DetectMultiplier: 3}, "unused": nil},
					Peers:    map[string]*BFDPeer{"192.0.2.1": {Profile: "fast"}, "192.0.2.2": nil},
				},
				BGP: &BGPConfig{Groups: map[string]*BGPGroup{"edge": {
					Neighbors: map[string]*BGPNeighbor{"192.0.2.1": {PeerAS: 65001}, "192.0.2.2": nil},
				}}},
				OSPF: &OSPFConfig{Areas: map[string]*OSPFArea{"0": {
					Interfaces: map[string]*OSPFInterface{"eth0": {Priority: &priority}, "eth1": nil},
				}}},
				VRRP: &VRRPConfig{Groups: map[string]*VRRPGroup{"1": {Priority: 100}, "2": nil}},
				MPLS: &MPLSConfig{Interfaces: []string{"eth0"}},
				EVPN: &EVPNConfig{VNIs: map[int]*EVPNVNI{10: {
					VNI: 10, VRFTargetImport: []string{"65000:10"}, VRFTargetExport: []string{"65000:20"},
				}}},
			}}
		}, func(c *RouterConfig) {
			p := c.Protocols
			p.BFD.Profiles["fast"].DetectMultiplier++
			p.BFD.Peers["192.0.2.1"].Profile = "slow"
			p.BGP.Groups["edge"].Neighbors["192.0.2.1"].PeerAS++
			*p.OSPF.Areas["0"].Interfaces["eth0"].Priority = 1
			p.VRRP.Groups["1"].Priority++
			p.MPLS.Interfaces[0] = "eth1"
			p.EVPN.VNIs[10].VRFTargetImport[0] = "65000:11"
			p.EVPN.VNIs[10].VRFTargetExport[0] = "65000:21"
		}},
		{"routing and policy", func() *RouterConfig {
			accept, localPref := false, uint32(100)
			return &RouterConfig{
				Routing: &RoutingConfig{StaticRoutes: []*StaticRoute{{Prefix: "192.0.2.0/24", Distance: 1}, nil}},
				RoutingInstances: map[string]*RoutingInstance{"blue": {
					Interfaces: []string{"eth0.10"}, VRFImport: []string{"in"}, VRFExport: []string{"out"},
					VRFTargetImport: []string{"65000:10"}, VRFTargetExport: []string{"65000:20"},
				}},
				Policy: &PolicyConfig{
					PrefixLists: map[string]*PrefixList{"local": {Prefixes: []string{"192.0.2.0/24"}}},
					PolicyStatements: map[string]*PolicyStatement{"out": {Terms: []*PolicyTerm{{
						From: &PolicyMatchConditions{PrefixLists: []string{"local"}},
						Then: &PolicyActions{Accept: &accept, LocalPreference: &localPref},
					}}}},
				},
			}
		}, func(c *RouterConfig) {
			c.Routing.StaticRoutes[0].Distance++
			vrf := c.RoutingInstances["blue"]
			for _, list := range [][]string{vrf.Interfaces, vrf.VRFImport, vrf.VRFExport, vrf.VRFTargetImport, vrf.VRFTargetExport} {
				list[0] = "changed"
			}
			c.Policy.PrefixLists["local"].Prefixes[0] = "198.51.100.0/24"
			term := c.Policy.PolicyStatements["out"].Terms[0]
			term.From.PrefixLists[0] = "other"
			*term.Then.Accept = true
			*term.Then.LocalPreference = 200
		}},
		{"class of service", func() *RouterConfig {
			return &RouterConfig{ClassOfService: &ClassOfServiceConfig{
				ForwardingClasses:      map[string]*ForwardingClass{"voice": {Queue: 1}, "old": nil},
				TrafficControlProfiles: map[string]*TrafficControlProfile{"wan": {ShapingRate: 1000000}, "old": nil},
				Interfaces:             map[string]*CoSInterface{"eth0": {OutputTrafficControlProfile: "wan"}, "eth1": nil},
			}}
		}, func(c *RouterConfig) {
			c.ClassOfService.ForwardingClasses["voice"].Queue++
			c.ClassOfService.TrafficControlProfiles["wan"].ShapingRate *= 2
			c.ClassOfService.Interfaces["eth0"].OutputTrafficControlProfile = "backup"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			running, want := tc.build(), tc.build()
			candidate := running.Clone()
			if !reflect.DeepEqual(candidate, want) {
				t.Fatal("clone lost configuration values")
			}
			tc.edit(candidate)
			if !reflect.DeepEqual(running, want) {
				t.Fatal("editing candidate changed running configuration")
			}
		})
	}
}

func TestNewSnapshotClonesConfig(t *testing.T) {
	cfg := &RouterConfig{
		System: &SystemConfig{HostName: "router1"},
		Interfaces: map[string]*InterfaceConfig{
			"ge-0/0/0": {
				Units: map[int]*Unit{
					0: {
						Family: map[string]*AddressFamily{
							"inet": {Addresses: []string{"192.0.2.1/24"}},
						},
					},
				},
			},
		},
	}

	snap := NewSnapshot(cfg, 1, "alice", "test")
	cfg.System.HostName = "router2"
	cfg.Interfaces["ge-0/0/0"].Units[0].Family["inet"].Addresses[0] = "192.0.2.2/24"

	if got := snap.Config.System.HostName; got != "router1" {
		t.Fatalf("snapshot hostname = %q, want router1", got)
	}
	if got := snap.Config.Interfaces["ge-0/0/0"].Units[0].Family["inet"].Addresses[0]; got != "192.0.2.1/24" {
		t.Fatalf("snapshot address = %q, want original address", got)
	}
}

func TestConfigSnapshotCloneIsDeep(t *testing.T) {
	snap := NewSnapshot(&RouterConfig{
		Policy: &PolicyConfig{
			PolicyStatements: map[string]*PolicyStatement{
				"EXPORT": {
					Terms: []*PolicyTerm{
						{
							Name: "t1",
							Then: &PolicyActions{Community: "65000:1"},
						},
					},
				},
			},
		},
	}, 1, "alice", "test")

	clone := snap.Clone()
	clone.Config.Policy.PolicyStatements["EXPORT"].Terms[0].Then.Community = "65000:2"

	if got := snap.Config.Policy.PolicyStatements["EXPORT"].Terms[0].Then.Community; got != "65000:1" {
		t.Fatalf("original snapshot community = %q, want unchanged", got)
	}
}
