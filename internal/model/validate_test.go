package model

import (
	"strings"
	"testing"

	"github.com/akam1o/arca-router/pkg/config"
)

func TestManagementValidationBoundaries(t *testing.T) {
	base := &RouterConfig{
		System: &SystemConfig{
			ConfigurationDatabase: &config.ConfigurationDatabase{MaxConfigurations: 10000},
			Services: &SystemServicesConfig{
				WebUI:      &WebUIConfig{ListenAddress: "::1", Port: 65535},
				Prometheus: &PrometheusConfig{ListenAddress: "192.0.2.1", Port: 9090},
				SNMP:       &SNMPConfig{ListenAddress: "localhost", Port: 161},
			},
		},
		Chassis: &ChassisConfig{Cluster: &ClusterConfig{
			Nodes: map[string]*ClusterNode{"edge": {Address: "2001:db8::1", Priority: 255}},
			Sync:  &ClusterSyncConfig{Etcd: &EtcdSyncConfig{Endpoints: []string{"http://localhost:2379"}}},
		}},
		Security: &SecurityConfig{
			RateLimit: &RateLimitConfig{PerIP: 1, PerUser: 1000},
			NETCONF:   &NETCONFSecurityConfig{SSH: &NETCONFSSHConfig{ListenAddress: "localhost", Port: 830}},
		},
	}
	if err := base.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, want string
		change     func(*RouterConfig)
	}{
		{"history overflow", "max-configurations", func(c *RouterConfig) { c.System.ConfigurationDatabase.MaxConfigurations++ }},
		{"public HTTP", "loopback", func(c *RouterConfig) { c.System.Services.WebUI.ListenAddress = "0.0.0.0" }},
		{"web port", "web-ui: port", func(c *RouterConfig) { c.System.Services.WebUI.Port++ }},
		{"web address", "web-ui: invalid", func(c *RouterConfig) { c.System.Services.WebUI.ListenAddress = "bad" }},
		{"metrics port", "prometheus: port", func(c *RouterConfig) { c.System.Services.Prometheus.Port = -1 }},
		{"metrics address", "prometheus: invalid", func(c *RouterConfig) { c.System.Services.Prometheus.ListenAddress = "bad" }},
		{"SNMP port", "snmp: port", func(c *RouterConfig) { c.System.Services.SNMP.Port = 65536 }},
		{"SNMP address", "snmp: invalid", func(c *RouterConfig) { c.System.Services.SNMP.ListenAddress = "bad" }},
		{"NETCONF port", "netconf ssh: port", func(c *RouterConfig) { c.Security.NETCONF.SSH.Port = -1 }},
		{"NETCONF address", "netconf ssh: invalid", func(c *RouterConfig) { c.Security.NETCONF.SSH.ListenAddress = "bad" }},
		{"per IP", "per-ip", func(c *RouterConfig) { c.Security.RateLimit.PerIP = -1 }},
		{"per user", "per-user", func(c *RouterConfig) { c.Security.RateLimit.PerUser++ }},
		{"missing cluster node", "node edge is nil", func(c *RouterConfig) { c.Chassis.Cluster.Nodes["edge"] = nil }},
		{"cluster address", "invalid address", func(c *RouterConfig) { c.Chassis.Cluster.Nodes["edge"].Address = "bad" }},
		{"cluster priority", "priority", func(c *RouterConfig) { c.Chassis.Cluster.Nodes["edge"].Priority++ }},
		{"empty sync endpoint", "endpoint", func(c *RouterConfig) { c.Chassis.Cluster.Sync.Etcd.Endpoints[0] = " " }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := base.Clone()
			tc.change(candidate)
			if err := candidate.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate() = %v, want error containing %q", err, tc.want)
			}
		})
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("candidate edits changed the baseline: %v", err)
	}
}

func TestValidateAllowsLegacyInterfaceNames(t *testing.T) {
	for _, name := range []string{"ge-0/0/0", "xe-1/2/3", "et-4/5/6", "ae0", "lo0", "irb", "fxp0"} {
		t.Run(name, func(t *testing.T) {
			cfg := NewRouterConfig()
			cfg.Interfaces[name] = &InterfaceConfig{}
			if err := cfg.Validate(); err != nil {
				t.Fatalf("Validate() error = %v", err)
			}
		})
	}
}

func TestValidateRejectsNilNestedConfigEntries(t *testing.T) {
	tests := []struct {
		name      string
		configure func(*RouterConfig)
		want      string
	}{
		{
			name: "interface",
			configure: func(cfg *RouterConfig) {
				cfg.Interfaces["ge-0/0/0"] = nil
			},
			want: "interface ge-0/0/0 is nil",
		},
		{
			name: "unit",
			configure: func(cfg *RouterConfig) {
				cfg.Interfaces["ge-0/0/0"] = &InterfaceConfig{Units: map[int]*Unit{0: nil}}
			},
			want: "interface ge-0/0/0 unit 0 is nil",
		},
		{
			name: "family",
			configure: func(cfg *RouterConfig) {
				cfg.Interfaces["ge-0/0/0"] = &InterfaceConfig{
					Units: map[int]*Unit{
						0: {Family: map[string]*AddressFamily{"inet": nil}},
					},
				}
			},
			want: "interface ge-0/0/0 unit 0 family inet is nil",
		},
		{
			name: "static route",
			configure: func(cfg *RouterConfig) {
				cfg.Routing = &RoutingConfig{StaticRoutes: []*StaticRoute{nil}}
			},
			want: "static route entry is nil",
		},
		{
			name: "bgp group",
			configure: func(cfg *RouterConfig) {
				cfg.Routing = &RoutingConfig{AutonomousSystem: 65000}
				cfg.Protocols = &ProtocolsConfig{
					BGP: &BGPConfig{Groups: map[string]*BGPGroup{"EBGP": nil}},
				}
			},
			want: "bgp group EBGP is nil",
		},
		{
			name: "bgp neighbor",
			configure: func(cfg *RouterConfig) {
				cfg.Routing = &RoutingConfig{AutonomousSystem: 65000}
				cfg.Protocols = &ProtocolsConfig{
					BGP: &BGPConfig{Groups: map[string]*BGPGroup{
						"EBGP": {Neighbors: map[string]*BGPNeighbor{"192.0.2.2": nil}},
					}},
				}
			},
			want: "bgp group EBGP neighbor 192.0.2.2 is nil",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := NewRouterConfig()
			tt.configure(cfg)
			err := cfg.Validate()
			if err == nil {
				t.Fatal("Validate() error = nil, want validation error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Validate() error = %v, want substring %q", err, tt.want)
			}
		})
	}
}
