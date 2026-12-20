package main

import (
	"log/slog"
	"math"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gosnmp/gosnmp"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	sbfrr "github.com/akam1o/arca-router/internal/southbound/frr"
	sbvpp "github.com/akam1o/arca-router/internal/southbound/vpp"
	"github.com/akam1o/arca-router/pkg/datastore"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

func TestEffectiveSNMPListenUsesFlagOverride(t *testing.T) {
	cfg := model.NewRouterConfig()
	cfg.System = &model.SystemConfig{
		Services: &model.SystemServicesConfig{
			SNMP: &model.SNMPConfig{
				Enabled:       true,
				ListenAddress: "127.0.0.1",
				Port:          1161,
			},
		},
	}

	got := effectiveSNMPListen(":2161", model.NewSnapshot(cfg, 1, "test", "test"))
	if got != ":2161" {
		t.Fatalf("effectiveSNMPListen() = %q, want %q", got, ":2161")
	}
}

func TestEffectiveSNMPListenUsesConfig(t *testing.T) {
	cfg := model.NewRouterConfig()
	cfg.System = &model.SystemConfig{
		Services: &model.SystemServicesConfig{
			SNMP: &model.SNMPConfig{
				Enabled:       true,
				ListenAddress: "127.0.0.1",
				Port:          1161,
			},
		},
	}

	got := effectiveSNMPListen("", model.NewSnapshot(cfg, 1, "test", "test"))
	if got != "127.0.0.1:1161" {
		t.Fatalf("effectiveSNMPListen() = %q, want %q", got, "127.0.0.1:1161")
	}
}

func TestEffectiveSNMPListenUsesConfigDefaults(t *testing.T) {
	cfg := model.NewRouterConfig()
	cfg.System = &model.SystemConfig{
		Services: &model.SystemServicesConfig{
			SNMP: &model.SNMPConfig{Enabled: true},
		},
	}

	got := effectiveSNMPListen("", model.NewSnapshot(cfg, 1, "test", "test"))
	if got != "127.0.0.1:161" {
		t.Fatalf("effectiveSNMPListen() = %q, want %q", got, "127.0.0.1:161")
	}
}

func TestEffectiveSNMPCommunityUsesConfig(t *testing.T) {
	cfg := model.NewRouterConfig()
	cfg.System = &model.SystemConfig{
		Services: &model.SystemServicesConfig{
			SNMP: &model.SNMPConfig{
				Enabled:   true,
				Community: "monitoring",
			},
		},
	}

	got := effectiveSNMPCommunity("", model.NewSnapshot(cfg, 1, "test", "test"))
	if got != "monitoring" {
		t.Fatalf("effectiveSNMPCommunity() = %q, want %q", got, "monitoring")
	}
}

func TestEffectiveSNMPCommunityRequiresExplicitCommunity(t *testing.T) {
	if got := effectiveSNMPCommunity("", nil); got != "" {
		t.Fatalf("effectiveSNMPCommunity() = %q, want empty community", got)
	}
}

func TestSNMPStartupMetrics(t *testing.T) {
	// Poll all objects before the first running snapshot or protocol sample.
	seen := map[string]bool{}
	for _, item := range snmpOIDs(metricsSource{}) {
		if seen[item.OID] {
			t.Errorf("duplicate OID %s", item.OID)
		}
		seen[item.OID] = true
		value, err := item.OnGet()
		if err != nil || value == nil {
			t.Errorf("%s: %v %v", item.Document, value, err)
		}
		switch item.OID {
		case snmpOIDSysUpTime, snmpOIDDaemonUptime:
			if item.Type != gosnmp.TimeTicks || snmpUintValue(t, value) != 0 {
				t.Errorf("%s: %v", item.Document, value)
			}
		case snmpOIDNETCONFTotal, snmpOIDNETCONFSuccess, snmpOIDNETCONFFailures, snmpOIDFRRBFDSessionDown, snmpOIDFRRBFDRxFail:
			if item.Type != gosnmp.Counter64 || snmpUintValue(t, value) != 0 {
				t.Errorf("%s: %v", item.Document, value)
			}
		case snmpOIDConfigVersion, snmpOIDNETCONFSessions, snmpOIDNETCONFConns:
			if item.Type != gosnmp.Gauge32 || snmpUintValue(t, value) != 0 {
				t.Errorf("%s: %v", item.Document, value)
			}
		}
	}
	for i := 1; i <= 49; i++ {
		if !seen[arcaSNMPBaseOID+"."+strconv.Itoa(i)+".0"] {
			t.Errorf("missing object %d", i)
		}
	}
	if snmpUptimeTicks(time.Now().Add(time.Hour)) != 0 || snmpUptimeTicks(time.Now().Add(-600*24*time.Hour)) != math.MaxUint32 || clampUint32(1<<32) != math.MaxUint32 {
		t.Error("SNMP 32-bit range not clamped")
	}
}

func TestSNMPListenerConflict(t *testing.T) {
	server := newSNMPServer(metricsSource{}, "test-community")
	if err := server.ListenUDP("udp4", "127.0.0.1:65536"); err == nil {
		t.Fatal("accepted invalid port")
	}
	if err := server.ListenUDP("udp4", "127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	defer server.Shutdown()
	if err := server.ListenUDP("udp4", "127.0.0.1:0"); err == nil {
		t.Error("double listen succeeded")
	}
	if ch, err := startSNMPServer(t.Context(), server.Address().String(), "test-community", metricsSource{}, nil); err == nil || ch != nil || !strings.Contains(err.Error(), "listen SNMP") {
		t.Errorf("listener conflict: %v", err)
	}
}

func TestSNMPEndpointExportsRouterMetrics(t *testing.T) {
	oldVersion := Version
	Version = "test-version"
	t.Cleanup(func() { Version = oldVersion })

	eng := engine.NewEngine(nil, slog.Default())
	cfg := model.NewRouterConfig()
	cfg.System = &model.SystemConfig{HostName: "router-snmp"}
	cfg.Chassis = &model.ChassisConfig{
		Cluster: &model.ClusterConfig{
			Enabled: true,
			Nodes: map[string]*model.ClusterNode{
				"node0": {Address: "192.0.2.10"},
				"node1": {Address: "192.0.2.11"},
			},
			Sync: &model.ClusterSyncConfig{
				Etcd: &model.EtcdSyncConfig{Endpoints: []string{"https://etcd1:2379"}},
			},
		},
	}
	cfg.Protocols = &model.ProtocolsConfig{
		VRRP: &model.VRRPConfig{Groups: map[string]*model.VRRPGroup{
			"10": {Interface: "ge-0/0/0", VirtualAddress: "192.0.2.1", Priority: 110, Preempt: true},
		}},
		EVPN: &model.EVPNConfig{VNIs: map[int]*model.EVPNVNI{
			10010: {
				VNI:             10010,
				Type:            "l2",
				BridgeDomain:    "BD-10",
				SourceInterface: "ge-0/0/0",
				MulticastGroup:  "239.0.0.10",
			},
			20010: {
				VNI:             20010,
				Type:            "l3",
				RoutingInstance: "BLUE",
			},
		}},
	}
	cfg.ClassOfService = &model.ClassOfServiceConfig{
		ForwardingClasses: map[string]*model.ForwardingClass{
			"best-effort":          {Queue: 0},
			"expedited-forwarding": {Queue: 5},
		},
		TrafficControlProfiles: map[string]*model.TrafficControlProfile{
			"WAN": {ShapingRate: 1000000000, SchedulerMap: "WAN-SCHED"},
		},
		Interfaces: map[string]*model.CoSInterface{
			"ge-0/0/0": {OutputTrafficControlProfile: "WAN"},
		},
	}
	eng.InitializeRunning(cfg, 42)

	server := newSNMPServer(metricsSource{
		startedAt: time.Now().Add(-1 * time.Second),
		engine:    eng,
		datastore: &datastore.Config{
			Backend:       datastore.BackendEtcd,
			EtcdEndpoints: []string{"https://etcd1:2379"},
		},
		configSync: fakeConfigSyncRuntimeSource{status: configSyncStatus{
			Enabled:         true,
			Healthy:         true,
			EtcdRevision:    123,
			RunningRevision: 120,
			RunningCommitID: "commit-120",
			LastCheck:       time.Unix(1700000100, 0),
			LastApply:       time.Unix(1700000200, 0),
		}},
		frr: fakeFRRVRRPSource{
			vrrpStatus: sbfrr.VRRPOperationalStatus{
				LastRun:          time.Unix(1700000300, 0),
				ConfiguredGroups: 1,
				ObservedGroups:   1,
				ActiveGroups:     1,
			},
			bfdStatus: sbfrr.BFDOperationalStatus{
				LastRun:           time.Unix(1700000400, 0),
				ConfiguredPeers:   1,
				ObservedPeers:     1,
				UpPeers:           1,
				SessionDownEvents: 2,
				RxFailPackets:     1,
			},
		},
		vpp: fakeVPPReconciliationSource{status: sbvpp.LCPReconciliationStatus{
			LastRun:   time.Unix(1700000000, 0),
			PairCount: 2,
		}, qos: sbvpp.QoSCapabilityStatus{
			LastCheck: time.Unix(1700000500, 0),
			Capabilities: pkgvpp.QoSCapabilities{
				MetadataBinding:     true,
				QueueScheduler:      true,
				Policer:             false,
				OperationalCounters: true,
			},
		}},
	}, "test-community")
	if err := server.ListenUDP("udp4", "127.0.0.1:0"); err != nil {
		t.Fatalf("ListenUDP() error = %v", err)
	}
	done := make(chan error, 1)
	go func() {
		done <- server.ServeForever()
	}()
	t.Cleanup(func() {
		server.Shutdown()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("ServeForever() error = %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("SNMP server did not stop")
		}
	})

	host, portText, err := net.SplitHostPort(server.Address().String())
	if err != nil {
		t.Fatalf("SplitHostPort() error = %v", err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatalf("Atoi(%q) error = %v", portText, err)
	}

	client := &gosnmp.GoSNMP{
		Target:    host,
		Port:      uint16(port),
		Community: "test-community",
		Version:   gosnmp.Version2c,
		Timeout:   time.Second,
		Retries:   1,
	}
	if err := client.Connect(); err != nil {
		t.Fatalf("SNMP Connect() error = %v", err)
	}
	t.Cleanup(func() {
		if client.Conn != nil {
			_ = client.Conn.Close()
		}
	})

	packet, err := client.Get([]string{
		snmpOIDConfigVersion,
		snmpOIDSysName,
		snmpOIDDaemonVersion,
		snmpOIDVPPLCPPairs,
		snmpOIDVPPLCPMismatch,
		snmpOIDVPPLCPError,
		snmpOIDVPPLCPLastRun,
		snmpOIDHAConfigured,
		snmpOIDHAConverged,
		snmpOIDHAVRPGroups,
		snmpOIDHAIssues,
		snmpOIDFRRVRRPConfigured,
		snmpOIDFRRVRRPObserved,
		snmpOIDFRRVRRPActive,
		snmpOIDFRRVRRPIssues,
		snmpOIDFRRVRRPError,
		snmpOIDFRRVRRPLastRun,
		snmpOIDCoSConfigured,
		snmpOIDCoSClasses,
		snmpOIDCoSProfiles,
		snmpOIDCoSBindings,
		snmpOIDCoSIntentOnly,
		snmpOIDFRRBFDConfigured,
		snmpOIDFRRBFDObserved,
		snmpOIDFRRBFDUp,
		snmpOIDFRRBFDDownPeers,
		snmpOIDFRRBFDSessionDown,
		snmpOIDFRRBFDRxFail,
		snmpOIDFRRBFDIssues,
		snmpOIDFRRBFDError,
		snmpOIDFRRBFDLastRun,
		snmpOIDEVPNConfigured,
		snmpOIDEVPNVNIs,
		snmpOIDEVPNL2VNIs,
		snmpOIDEVPNL3VNIs,
		snmpOIDEVPNMulticastVNIs,
		snmpOIDCoSMetadata,
		snmpOIDCoSScheduler,
		snmpOIDCoSPolicer,
		snmpOIDCoSCounters,
		snmpOIDCoSCapabilityErr,
		snmpOIDCoSCapabilityLast,
	})
	if err != nil {
		t.Fatalf("SNMP Get() error = %v", err)
	}
	if len(packet.Variables) != 42 {
		t.Fatalf("SNMP variables = %d, want 42", len(packet.Variables))
	}
	if got := snmpUintValue(t, packet.Variables[0].Value); got != 42 {
		t.Fatalf("%s = %d, want 42", snmpOIDConfigVersion, got)
	}
	if got := string(packet.Variables[1].Value.([]byte)); got != "router-snmp" {
		t.Fatalf("%s = %q, want router-snmp", snmpOIDSysName, got)
	}
	if got := string(packet.Variables[2].Value.([]byte)); got != "test-version" {
		t.Fatalf("%s = %q, want test-version", snmpOIDDaemonVersion, got)
	}
	if got := snmpUintValue(t, packet.Variables[3].Value); got != 2 {
		t.Fatalf("%s = %d, want 2", snmpOIDVPPLCPPairs, got)
	}
	if got := snmpUintValue(t, packet.Variables[4].Value); got != 0 {
		t.Fatalf("%s = %d, want 0", snmpOIDVPPLCPMismatch, got)
	}
	if got := snmpUintValue(t, packet.Variables[5].Value); got != 0 {
		t.Fatalf("%s = %d, want 0", snmpOIDVPPLCPError, got)
	}
	if got := snmpUintValue(t, packet.Variables[6].Value); got != 1700000000 {
		t.Fatalf("%s = %d, want 1700000000", snmpOIDVPPLCPLastRun, got)
	}
	if got := snmpUintValue(t, packet.Variables[7].Value); got != 1 {
		t.Fatalf("%s = %d, want 1", snmpOIDHAConfigured, got)
	}
	if got := snmpUintValue(t, packet.Variables[8].Value); got != 1 {
		t.Fatalf("%s = %d, want 1", snmpOIDHAConverged, got)
	}
	if got := snmpUintValue(t, packet.Variables[9].Value); got != 1 {
		t.Fatalf("%s = %d, want 1", snmpOIDHAVRPGroups, got)
	}
	if got := snmpUintValue(t, packet.Variables[10].Value); got != 0 {
		t.Fatalf("%s = %d, want 0", snmpOIDHAIssues, got)
	}
	if got := snmpUintValue(t, packet.Variables[11].Value); got != 1 {
		t.Fatalf("%s = %d, want 1", snmpOIDFRRVRRPConfigured, got)
	}
	if got := snmpUintValue(t, packet.Variables[12].Value); got != 1 {
		t.Fatalf("%s = %d, want 1", snmpOIDFRRVRRPObserved, got)
	}
	if got := snmpUintValue(t, packet.Variables[13].Value); got != 1 {
		t.Fatalf("%s = %d, want 1", snmpOIDFRRVRRPActive, got)
	}
	if got := snmpUintValue(t, packet.Variables[14].Value); got != 0 {
		t.Fatalf("%s = %d, want 0", snmpOIDFRRVRRPIssues, got)
	}
	if got := snmpUintValue(t, packet.Variables[15].Value); got != 0 {
		t.Fatalf("%s = %d, want 0", snmpOIDFRRVRRPError, got)
	}
	if got := snmpUintValue(t, packet.Variables[16].Value); got != 1700000300 {
		t.Fatalf("%s = %d, want 1700000300", snmpOIDFRRVRRPLastRun, got)
	}
	if got := snmpUintValue(t, packet.Variables[17].Value); got != 1 {
		t.Fatalf("%s = %d, want 1", snmpOIDCoSConfigured, got)
	}
	if got := snmpUintValue(t, packet.Variables[18].Value); got != 2 {
		t.Fatalf("%s = %d, want 2", snmpOIDCoSClasses, got)
	}
	if got := snmpUintValue(t, packet.Variables[19].Value); got != 1 {
		t.Fatalf("%s = %d, want 1", snmpOIDCoSProfiles, got)
	}
	if got := snmpUintValue(t, packet.Variables[20].Value); got != 1 {
		t.Fatalf("%s = %d, want 1", snmpOIDCoSBindings, got)
	}
	if got := snmpUintValue(t, packet.Variables[21].Value); got != 1 {
		t.Fatalf("%s = %d, want 1", snmpOIDCoSIntentOnly, got)
	}
	if got := snmpUintValue(t, packet.Variables[22].Value); got != 1 {
		t.Fatalf("%s = %d, want 1", snmpOIDFRRBFDConfigured, got)
	}
	if got := snmpUintValue(t, packet.Variables[23].Value); got != 1 {
		t.Fatalf("%s = %d, want 1", snmpOIDFRRBFDObserved, got)
	}
	if got := snmpUintValue(t, packet.Variables[24].Value); got != 1 {
		t.Fatalf("%s = %d, want 1", snmpOIDFRRBFDUp, got)
	}
	if got := snmpUintValue(t, packet.Variables[25].Value); got != 0 {
		t.Fatalf("%s = %d, want 0", snmpOIDFRRBFDDownPeers, got)
	}
	if got := snmpUintValue(t, packet.Variables[26].Value); got != 2 {
		t.Fatalf("%s = %d, want 2", snmpOIDFRRBFDSessionDown, got)
	}
	if got := snmpUintValue(t, packet.Variables[27].Value); got != 1 {
		t.Fatalf("%s = %d, want 1", snmpOIDFRRBFDRxFail, got)
	}
	if got := snmpUintValue(t, packet.Variables[28].Value); got != 0 {
		t.Fatalf("%s = %d, want 0", snmpOIDFRRBFDIssues, got)
	}
	if got := snmpUintValue(t, packet.Variables[29].Value); got != 0 {
		t.Fatalf("%s = %d, want 0", snmpOIDFRRBFDError, got)
	}
	if got := snmpUintValue(t, packet.Variables[30].Value); got != 1700000400 {
		t.Fatalf("%s = %d, want 1700000400", snmpOIDFRRBFDLastRun, got)
	}
	if got := snmpUintValue(t, packet.Variables[31].Value); got != 1 {
		t.Fatalf("%s = %d, want 1", snmpOIDEVPNConfigured, got)
	}
	if got := snmpUintValue(t, packet.Variables[32].Value); got != 2 {
		t.Fatalf("%s = %d, want 2", snmpOIDEVPNVNIs, got)
	}
	if got := snmpUintValue(t, packet.Variables[33].Value); got != 1 {
		t.Fatalf("%s = %d, want 1", snmpOIDEVPNL2VNIs, got)
	}
	if got := snmpUintValue(t, packet.Variables[34].Value); got != 1 {
		t.Fatalf("%s = %d, want 1", snmpOIDEVPNL3VNIs, got)
	}
	if got := snmpUintValue(t, packet.Variables[35].Value); got != 1 {
		t.Fatalf("%s = %d, want 1", snmpOIDEVPNMulticastVNIs, got)
	}
	if got := snmpUintValue(t, packet.Variables[36].Value); got != 1 {
		t.Fatalf("%s = %d, want 1", snmpOIDCoSMetadata, got)
	}
	if got := snmpUintValue(t, packet.Variables[37].Value); got != 1 {
		t.Fatalf("%s = %d, want 1", snmpOIDCoSScheduler, got)
	}
	if got := snmpUintValue(t, packet.Variables[38].Value); got != 0 {
		t.Fatalf("%s = %d, want 0", snmpOIDCoSPolicer, got)
	}
	if got := snmpUintValue(t, packet.Variables[39].Value); got != 1 {
		t.Fatalf("%s = %d, want 1", snmpOIDCoSCounters, got)
	}
	if got := snmpUintValue(t, packet.Variables[40].Value); got != 0 {
		t.Fatalf("%s = %d, want 0", snmpOIDCoSCapabilityErr, got)
	}
	if got := snmpUintValue(t, packet.Variables[41].Value); got != 1700000500 {
		t.Fatalf("%s = %d, want 1700000500", snmpOIDCoSCapabilityLast, got)
	}
}

func TestStartSNMPServerRejectsEmptyCommunity(t *testing.T) {
	if _, err := startSNMPServer(t.Context(), "127.0.0.1:0", "", metricsSource{}, nil); err == nil {
		t.Fatal("startSNMPServer() error = nil, want empty community error")
	}
}

func TestStartSNMPServerRejectsWeakCommunity(t *testing.T) {
	_, err := startSNMPServer(t.Context(), "127.0.0.1:0", "public", metricsSource{}, nil)
	if err == nil {
		t.Fatal("startSNMPServer() error = nil, want weak community error")
	}
	if strings.Contains(err.Error(), "public") {
		t.Fatalf("startSNMPServer() error leaked community: %v", err)
	}
}

func snmpUintValue(t *testing.T, value interface{}) uint64 {
	t.Helper()
	switch v := value.(type) {
	case int:
		return uint64(v)
	case uint:
		return uint64(v)
	case uint32:
		return uint64(v)
	case uint64:
		return v
	default:
		t.Fatalf("unexpected SNMP value type %T", value)
		return 0
	}
}
