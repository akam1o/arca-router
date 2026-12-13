package frr

import (
	"strings"
	"testing"

	"github.com/akam1o/arca-router/pkg/config"
)

func TestGenerateFRRConfig(t *testing.T) {
	tests := []struct {
		name    string
		cfg     *config.Config
		wantErr bool
		checks  func(*testing.T, *Config)
	}{
		{
			name: "complete configuration with BGP, OSPF, and static routes",
			cfg: &config.Config{
				System: &config.SystemConfig{
					HostName: "router1",
				},
				Interfaces: map[string]*config.Interface{
					"ge-0/0/0": {
						Units: map[int]*config.Unit{
							0: {
								Family: map[string]*config.Family{
									"inet": {
										Addresses: []string{"10.0.1.1/24"},
									},
								},
							},
						},
					},
				},
				RoutingOptions: &config.RoutingOptions{
					AutonomousSystem: 65001,
					RouterID:         "10.0.1.1",
					StaticRoutes: []*config.StaticRoute{
						{Prefix: "0.0.0.0/0", NextHop: "10.0.1.254"},
					},
				},
				Protocols: &config.ProtocolConfig{
					BGP: &config.BGPConfig{
						Groups: map[string]*config.BGPGroup{
							"IBGP": {
								Neighbors: map[string]*config.BGPNeighbor{
									"10.0.1.2": {
										IP:          "10.0.1.2",
										PeerAS:      65001,
										Description: "Internal Peer",
									},
								},
							},
						},
					},
					OSPF: &config.OSPFConfig{
						RouterID: "10.0.1.1",
						Areas: map[string]*config.OSPFArea{
							"0.0.0.0": {
								AreaID: "0.0.0.0",
								Interfaces: map[string]*config.OSPFInterface{
									"ge-0/0/0": {
										Name: "ge-0/0/0",
									},
								},
							},
						},
					},
				},
			},
			wantErr: false,
			checks: func(t *testing.T, frrCfg *Config) {
				if frrCfg.Hostname != "router1" {
					t.Errorf("Hostname = %s, want router1", frrCfg.Hostname)
				}
				if frrCfg.BGP == nil {
					t.Error("BGP config is nil")
				}
				if frrCfg.OSPF == nil {
					t.Error("OSPF config is nil")
				}
				if len(frrCfg.StaticRoutes) != 1 {
					t.Errorf("len(StaticRoutes) = %d, want 1", len(frrCfg.StaticRoutes))
				}
				if len(frrCfg.InterfaceMapping) == 0 {
					t.Error("InterfaceMapping is empty")
				}
			},
		},
		{
			name: "BGP only",
			cfg: &config.Config{
				System: &config.SystemConfig{
					HostName: "bgp-router",
				},
				Interfaces: map[string]*config.Interface{
					"ge-0/0/0": {
						Units: map[int]*config.Unit{
							0: {
								Family: map[string]*config.Family{
									"inet": {
										Addresses: []string{"10.0.1.1/24"},
									},
								},
							},
						},
					},
				},
				RoutingOptions: &config.RoutingOptions{
					AutonomousSystem: 65001,
					RouterID:         "10.0.1.1",
				},
				Protocols: &config.ProtocolConfig{
					BGP: &config.BGPConfig{
						Groups: map[string]*config.BGPGroup{
							"EBGP": {
								Neighbors: map[string]*config.BGPNeighbor{
									"10.0.2.2": {
										IP:     "10.0.2.2",
										PeerAS: 65002,
									},
								},
							},
						},
					},
				},
			},
			wantErr: false,
			checks: func(t *testing.T, frrCfg *Config) {
				if frrCfg.BGP == nil {
					t.Fatal("BGP config is nil")
				}
				if frrCfg.BGP.ASN != 65001 {
					t.Errorf("BGP ASN = %d, want 65001", frrCfg.BGP.ASN)
				}
				if frrCfg.OSPF != nil {
					t.Error("OSPF config should be nil")
				}
			},
		},
		{
			name: "OSPFv3 only",
			cfg: &config.Config{
				Interfaces: map[string]*config.Interface{
					"ge-0/0/0": {
						Units: map[int]*config.Unit{
							0: {
								Family: map[string]*config.Family{
									"inet6": {
										Addresses: []string{"2001:db8::1/64"},
									},
								},
							},
						},
					},
				},
				Protocols: &config.ProtocolConfig{
					OSPF3: &config.OSPFConfig{
						Areas: map[string]*config.OSPFArea{
							"0.0.0.0": {
								AreaID: "0.0.0.0",
								Interfaces: map[string]*config.OSPFInterface{
									"ge-0/0/0": {Name: "ge-0/0/0", Metric: 20},
								},
							},
						},
					},
				},
			},
			wantErr: false,
			checks: func(t *testing.T, frrCfg *Config) {
				if frrCfg.OSPF3 == nil {
					t.Fatal("OSPF3 config is nil")
				}
				if !frrCfg.OSPF3.IsOSPFv3 {
					t.Fatal("OSPF3 IsOSPFv3 = false, want true")
				}
				if len(frrCfg.OSPF3.Networks) != 0 {
					t.Fatalf("OSPF3 networks = %d, want 0", len(frrCfg.OSPF3.Networks))
				}
				if len(frrCfg.OSPF3.Interfaces) != 1 || frrCfg.OSPF3.Interfaces[0].Name != "ge0-0-0" {
					t.Fatalf("OSPF3 interfaces = %#v, want ge0-0-0", frrCfg.OSPF3.Interfaces)
				}
			},
		},
		{
			name:    "nil config",
			cfg:     nil,
			wantErr: true,
		},
		{
			name: "BGP without AS number",
			cfg: &config.Config{
				System: &config.SystemConfig{
					HostName: "router",
				},
				Interfaces:     map[string]*config.Interface{},
				RoutingOptions: &config.RoutingOptions{
					// Missing AutonomousSystem
				},
				Protocols: &config.ProtocolConfig{
					BGP: &config.BGPConfig{
						Groups: map[string]*config.BGPGroup{},
					},
				},
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := GenerateFRRConfig(tt.cfg)
			if (err != nil) != tt.wantErr {
				t.Errorf("GenerateFRRConfig() error = %v, wantErr %v", err, tt.wantErr)
				return
			}

			if !tt.wantErr && tt.checks != nil {
				tt.checks(t, got)
			}
		})
	}
}

func TestGenerateFRRConfigFile(t *testing.T) {
	tests := []struct {
		name    string
		cfg     *Config
		want    []string
		wantErr bool
	}{
		{
			name: "complete FRR config file",
			cfg: &Config{
				Hostname:     "router1",
				LogFile:      "/var/log/frr/frr.log",
				LogTimestamp: true,
				BGP: &BGPConfig{
					ASN:         65001,
					RouterID:    "10.0.1.1",
					IPv4Unicast: true,
					Neighbors: []BGPNeighbor{
						{IP: "10.0.1.2", RemoteAS: 65001},
					},
				},
				OSPF: &OSPFConfig{
					RouterID: "10.0.1.1",
					Networks: []OSPFNetwork{
						{Prefix: "10.0.1.0/24", AreaID: "0"},
					},
				},
				StaticRoutes: []StaticRoute{
					{Prefix: "0.0.0.0/0", NextHop: "10.0.1.254"},
				},
			},
			want: []string{
				"hostname router1",
				"log file /var/log/frr/frr.log",
				"log timestamp precision 3",
				"ip route 0.0.0.0/0 10.0.1.254",
				"router bgp 65001",
				"router ospf",
				"line vty",
			},
			wantErr: false,
		},
		{
			name: "minimal config",
			cfg: &Config{
				Hostname: "minimal",
			},
			want: []string{
				"hostname minimal",
				"line vty",
			},
			wantErr: false,
		},
		{
			name: "OSPFv3 config file",
			cfg: &Config{
				OSPF3: &OSPFConfig{
					IsOSPFv3: true,
					Interfaces: []OSPFInterface{
						{Name: "ge0-0-0", AreaID: "0.0.0.0"},
					},
				},
			},
			want: []string{
				"router ospf6",
				"interface ge0-0-0",
				"ipv6 ospf6 area 0.0.0.0",
			},
			wantErr: false,
		},
		{
			name:    "nil config",
			cfg:     nil,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := GenerateFRRConfigFile(tt.cfg)
			if (err != nil) != tt.wantErr {
				t.Errorf("GenerateFRRConfigFile() error = %v, wantErr %v", err, tt.wantErr)
				return
			}

			if !tt.wantErr {
				for _, want := range tt.want {
					if !strings.Contains(got, want) {
						t.Errorf("GenerateFRRConfigFile() output missing expected string:\nWant: %s\nGot:\n%s", want, got)
					}
				}
			}
		})
	}
}

func TestGenerateFRRConfigFileRejectsUnknownPolicyReferences(t *testing.T) {
	tests := []struct {
		name string
		cfg  *Config
		want string
	}{
		{
			name: "BGP import route-map",
			cfg: &Config{
				BGP: &BGPConfig{
					ASN:         65000,
					IPv4Unicast: true,
					Neighbors: []BGPNeighbor{
						{IP: "192.0.2.2", RemoteAS: 65001, RouteMapIn: "MISSING-IN"},
					},
				},
			},
			want: "BGP neighbor 192.0.2.2 import references unknown route-map MISSING-IN",
		},
		{
			name: "BGP export route-map",
			cfg: &Config{
				BGP: &BGPConfig{
					ASN:         65000,
					IPv4Unicast: true,
					Neighbors: []BGPNeighbor{
						{IP: "192.0.2.2", RemoteAS: 65001, RouteMapOut: "MISSING-OUT"},
					},
				},
			},
			want: "BGP neighbor 192.0.2.2 export references unknown route-map MISSING-OUT",
		},
		{
			name: "VRF import route-map",
			cfg: &Config{
				VRFs: []VRFConfig{{Name: "BLUE", ImportRouteMap: "MISSING-IN"}},
			},
			want: "VRF BLUE import references unknown route-map MISSING-IN",
		},
		{
			name: "VRF export route-map",
			cfg: &Config{
				VRFs: []VRFConfig{{Name: "BLUE", ExportRouteMap: "MISSING-OUT"}},
			},
			want: "VRF BLUE export references unknown route-map MISSING-OUT",
		},
		{
			name: "route-map AS-path access-list",
			cfg: &Config{
				RouteMaps: []RouteMap{{
					Name: "IMPORT",
					Entries: []RouteMapEntry{
						{Seq: 10, Action: "permit", MatchASPath: "MISSING-AS"},
					},
				}},
			},
			want: "route-map IMPORT entry 10 references unknown AS-path access-list MISSING-AS",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := GenerateFRRConfigFile(tt.cfg)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("GenerateFRRConfigFile() error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestGenerateFRRConfigFileAllowsPolicyReferences(t *testing.T) {
	text, err := GenerateFRRConfigFile(&Config{
		ASPathAccessLists: []ASPathAccessList{{
			Name:    "CUSTOMER-AS",
			Entries: []ASPathAccessListEntry{{Seq: 10, Action: "permit", Regex: "^65001_"}},
		}},
		RouteMaps: []RouteMap{{
			Name: "IMPORT",
			Entries: []RouteMapEntry{
				{Seq: 10, Action: "permit", MatchASPath: "CUSTOMER-AS"},
			},
		}},
		BGP: &BGPConfig{
			ASN:         65000,
			IPv4Unicast: true,
			Neighbors: []BGPNeighbor{
				{IP: "192.0.2.2", RemoteAS: 65001, RouteMapIn: "IMPORT"},
			},
		},
		VRFs: []VRFConfig{{Name: "BLUE", ASN: 65000, ImportRouteMap: "IMPORT"}},
	})
	if err != nil {
		t.Fatalf("GenerateFRRConfigFile() error = %v", err)
	}
	for _, want := range []string{
		"bgp as-path access-list CUSTOMER-AS seq 10 permit ^65001_",
		"route-map IMPORT permit 10",
		" match as-path CUSTOMER-AS",
		"  neighbor 192.0.2.2 route-map IMPORT in",
		"  route-map vpn import IMPORT",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("FRR config missing %q:\n%s", want, text)
		}
	}
}

func TestBuildInterfaceMapping(t *testing.T) {
	cfg := &config.Config{
		Interfaces: map[string]*config.Interface{
			"ge-0/0/0": {Aggregate: "ae0"},
			"ae0":      {LACP: true},
			"xe-1/2/3": {},
		},
	}

	frrCfg := &Config{
		InterfaceMapping: make(map[string]string),
	}

	err := buildInterfaceMapping(cfg, frrCfg)
	if err != nil {
		t.Fatalf("buildInterfaceMapping() error = %v", err)
	}

	if len(frrCfg.InterfaceMapping) != 2 {
		t.Errorf("len(InterfaceMapping) = %d, want 2", len(frrCfg.InterfaceMapping))
	}

	// Check specific mappings
	if linux, ok := frrCfg.InterfaceMapping["ge-0/0/0"]; !ok {
		t.Error("ge-0/0/0 not in mapping")
	} else if linux != "ge0-0-0" {
		t.Errorf("ge-0/0/0 mapped to %s, want ge0-0-0", linux)
	}
}

func TestHasIPAddress(t *testing.T) {
	iface := &config.Interface{
		Units: map[int]*config.Unit{
			0: {
				Family: map[string]*config.Family{
					"inet": {
						Addresses: []string{"10.0.1.1/24", "192.168.1.1/24"},
					},
					"inet6": {
						Addresses: []string{"2001:db8::1/64"},
					},
				},
			},
		},
	}

	tests := []struct {
		name   string
		ipAddr string
		want   bool
	}{
		{"IPv4 address present", "10.0.1.1", true},
		{"IPv4 address present (second)", "192.168.1.1", true},
		{"IPv6 address present", "2001:db8::1", true},
		{"IPv4 address not present", "10.0.2.1", false},
		{"IPv6 address not present", "2001:db8::2", false},
		{"invalid IP", "invalid", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := hasIPAddress(iface, tt.ipAddr)
			if got != tt.want {
				t.Errorf("hasIPAddress(%s) = %v, want %v", tt.ipAddr, got, tt.want)
			}
		})
	}
}

// TestConvertBGPConfigPolicyValidation tests validation of policy references
func TestConvertBGPConfigPolicyValidation(t *testing.T) {
	tests := []struct {
		name    string
		cfg     *config.Config
		wantErr bool
		errMsg  string
	}{
		{
			name: "valid policy references",
			cfg: &config.Config{
				RoutingOptions: &config.RoutingOptions{
					AutonomousSystem: 65001,
					RouterID:         "10.0.1.1",
				},
				PolicyOptions: &config.PolicyOptions{
					PolicyStatements: map[string]*config.PolicyStatement{
						"IMPORT-POLICY": {Name: "IMPORT-POLICY"},
						"EXPORT-POLICY": {Name: "EXPORT-POLICY"},
					},
				},
				Protocols: &config.ProtocolConfig{
					BGP: &config.BGPConfig{
						Groups: map[string]*config.BGPGroup{
							"external": {
								Import: "IMPORT-POLICY",
								Export: "EXPORT-POLICY",
								Neighbors: map[string]*config.BGPNeighbor{
									"10.0.1.2": {IP: "10.0.1.2", PeerAS: 65002},
								},
							},
						},
					},
				},
			},
			wantErr: false,
		},
		{
			name: "missing import policy",
			cfg: &config.Config{
				RoutingOptions: &config.RoutingOptions{
					AutonomousSystem: 65001,
					RouterID:         "10.0.1.1",
				},
				PolicyOptions: &config.PolicyOptions{
					PolicyStatements: map[string]*config.PolicyStatement{
						"EXPORT-POLICY": {Name: "EXPORT-POLICY"},
					},
				},
				Protocols: &config.ProtocolConfig{
					BGP: &config.BGPConfig{
						Groups: map[string]*config.BGPGroup{
							"external": {
								Import: "NONEXISTENT-POLICY",
								Export: "EXPORT-POLICY",
								Neighbors: map[string]*config.BGPNeighbor{
									"10.0.1.2": {IP: "10.0.1.2", PeerAS: 65002},
								},
							},
						},
					},
				},
			},
			wantErr: true,
			errMsg:  "import policy 'NONEXISTENT-POLICY' but policy-statement does not exist",
		},
		{
			name: "missing export policy",
			cfg: &config.Config{
				RoutingOptions: &config.RoutingOptions{
					AutonomousSystem: 65001,
					RouterID:         "10.0.1.1",
				},
				PolicyOptions: &config.PolicyOptions{
					PolicyStatements: map[string]*config.PolicyStatement{
						"IMPORT-POLICY": {Name: "IMPORT-POLICY"},
					},
				},
				Protocols: &config.ProtocolConfig{
					BGP: &config.BGPConfig{
						Groups: map[string]*config.BGPGroup{
							"external": {
								Import: "IMPORT-POLICY",
								Export: "NONEXISTENT-EXPORT",
								Neighbors: map[string]*config.BGPNeighbor{
									"10.0.1.2": {IP: "10.0.1.2", PeerAS: 65002},
								},
							},
						},
					},
				},
			},
			wantErr: true,
			errMsg:  "export policy 'NONEXISTENT-EXPORT' but policy-statement does not exist",
		},
		{
			name: "policy reference with no policy-options configured",
			cfg: &config.Config{
				RoutingOptions: &config.RoutingOptions{
					AutonomousSystem: 65001,
					RouterID:         "10.0.1.1",
				},
				Protocols: &config.ProtocolConfig{
					BGP: &config.BGPConfig{
						Groups: map[string]*config.BGPGroup{
							"external": {
								Import: "IMPORT-POLICY",
								Neighbors: map[string]*config.BGPNeighbor{
									"10.0.1.2": {IP: "10.0.1.2", PeerAS: 65002},
								},
							},
						},
					},
				},
			},
			wantErr: true,
			errMsg:  "import policy 'IMPORT-POLICY' but no policy-options are configured",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := convertBGPConfig(tt.cfg, nil)
			if (err != nil) != tt.wantErr {
				t.Errorf("convertBGPConfig() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if err != nil && tt.errMsg != "" {
				if !strings.Contains(err.Error(), tt.errMsg) {
					t.Errorf("convertBGPConfig() error = %v, expected to contain %q", err, tt.errMsg)
				}
			}
		})
	}
}

func TestWithExplicitNodeExits(t *testing.T) {
	in := strings.Join([]string{
		"!",
		"hostname r1",
		"!",
		"router bgp 65001",
		" neighbor 10.0.0.2 remote-as 65002",
		" !",
		" address-family ipv4 unicast",
		"  neighbor 10.0.0.2 activate",
		" exit-address-family",
		"!",
		"bfd",
		" peer 10.0.0.2",
		"  detect-multiplier 3",
		" !",
		"!",
		"router ospf6",
		" ospf6 router-id 10.0.0.1",
		"!",
		"interface ge0-0-1",
		" ipv6 ospf6 area 0.0.0.0",
		"!",
		"line vty",
		"!",
		"end",
	}, "\n") + "\n"
	want := strings.Join([]string{
		"!",
		"hostname r1",
		"!",
		"router bgp 65001",
		" neighbor 10.0.0.2 remote-as 65002",
		" !",
		" address-family ipv4 unicast",
		"  neighbor 10.0.0.2 activate",
		" exit-address-family",
		"!",
		"exit",
		"bfd",
		" peer 10.0.0.2",
		"  detect-multiplier 3",
		" !",
		"!",
		" exit",
		"exit",
		"router ospf6",
		" ospf6 router-id 10.0.0.1",
		"!",
		"exit",
		"interface ge0-0-1",
		" ipv6 ospf6 area 0.0.0.0",
		"!",
		"exit",
		"line vty",
		"!",
		"end",
	}, "\n") + "\n"
	if got := withExplicitNodeExits(in); got != want {
		t.Fatalf("withExplicitNodeExits() =\n%s\nwant\n%s", got, want)
	}
}

func TestWithExplicitNodeExitsKeepsVRFExit(t *testing.T) {
	in := "vrf BLUE\n exit-vrf\n!\nrouter bgp 65001 vrf BLUE\n !\n address-family ipv4 unicast\n  import vpn\n exit-address-family\n!\nline vty\n!\nend\n"
	want := "vrf BLUE\n exit-vrf\n!\nrouter bgp 65001 vrf BLUE\n !\n address-family ipv4 unicast\n  import vpn\n exit-address-family\n!\nexit\nline vty\n!\nend\n"
	if got := withExplicitNodeExits(in); got != want {
		t.Fatalf("withExplicitNodeExits() =\n%s\nwant\n%s", got, want)
	}
}

func TestGenerateFRRConfigFileAnchorsUnconfiguredInterfaces(t *testing.T) {
	got, err := GenerateFRRConfigFile(&Config{
		Hostname:         "r1",
		InterfaceMapping: map[string]string{"ge-0/0/0": "ge0-0-0", "ge-0/0/1": "ge0-0-1"},
		VRRP: &VRRPConfig{Groups: []VRRPGroup{
			{ID: 10, Interface: "ge0-0-0", VirtualAddress: "192.0.2.254"},
		}},
	})
	if err != nil {
		t.Fatalf("GenerateFRRConfigFile() error = %v", err)
	}
	if strings.Count(got, "interface ge0-0-0\n") != 1 {
		t.Fatalf("interface ge0-0-0 must appear once:\n%s", got)
	}
	if !strings.Contains(got, "interface ge0-0-1\nexit\n") {
		t.Fatalf("missing empty anchor for ge0-0-1:\n%s", got)
	}
}

func TestGenerateFRRConfigFileDefinesVRFsBeforeBGP(t *testing.T) {
	got, err := GenerateFRRConfigFile(&Config{
		Hostname: "r1",
		BGP:      &BGPConfig{ASN: 65001, IPv4Unicast: true},
		VRFs: []VRFConfig{{
			Name: "BLUE", ASN: 65001, VNI: 5000, RouteDistinguisher: "65000:100",
			ImportTargets: []string{"65000:100"}, ExportTargets: []string{"65000:100"},
		}},
	})
	if err != nil {
		t.Fatalf("GenerateFRRConfigFile() error = %v", err)
	}
	vrf := strings.Index(got, "vrf BLUE\n")
	bgp := strings.Index(got, "router bgp 65001\n")
	bgpVRF := strings.Index(got, "router bgp 65001 vrf BLUE\n")
	if vrf < 0 || bgp < 0 || bgpVRF < 0 || vrf >= bgp || bgp >= bgpVRF {
		t.Fatalf("want vrf definition, then default BGP, then BGP VRF:\n%s", got)
	}
}
