package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	apiv1 "github.com/akam1o/arca-router/api/v1"
	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	sbfrr "github.com/akam1o/arca-router/internal/southbound/frr"
	sbvpp "github.com/akam1o/arca-router/internal/southbound/vpp"
	"github.com/akam1o/arca-router/pkg/datastore"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

type databaseSample struct{ err error }

func BenchmarkRouteWatchScrape(b *testing.B) {
	m := &routeMonitor{}
	rows := []*apiv1.RouteWatchStatus{
		{Destination: "10.42.2.2", State: "ok", ZebraPrefix: "10.42.2.0/24", KernelPrefix: "10.42.2.0/24", VppPrefix: "10.42.2.0/24"},
		{Destination: "2001:db8:2::2", State: "ok", ZebraPrefix: "2001:db8:2::/64", KernelPrefix: "2001:db8:2::/64", VppPrefix: "2001:db8:2::/64"},
	}
	m.watches.Store(&rows)
	m.zebra.Store(&zebraSample{seen: true, candidate: &apiv1.RouteNetlinkStatus{Available: true}})
	source := metricsSource{netlink: m, database: databaseSample{}, frr: fakeBGPMonitor{},
		vpp: fakeVPPReconciliationSource{recovery: sbvpp.RecoveryStatus{LastRestore: time.Now()}}}
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	b.ReportAllocs()
	for b.Loop() {
		rec.Body.Reset()
		source.handleMetrics(rec, req)
	}
	b.ReportMetric(float64(rec.Body.Len()), "response-B")
}

func (d databaseSample) SQLiteStatus(context.Context) (datastore.SQLiteStatus, error) {
	return datastore.SQLiteStatus{Schema: 3, Revisions: 7, Deleted: 4, CheckpointObserved: true, CheckpointFrames: 48, CheckpointCopied: 29}, d.err
}

func TestDatabaseMetrics(t *testing.T) {
	for _, err := range []error{nil, os.ErrPermission} {
		source := metricsSource{database: databaseSample{err}}
		rec := httptest.NewRecorder()
		source.handleMetrics(rec, httptest.NewRequest("GET", "/metrics", nil))
		text := rec.Body.String()
		if err != nil {
			if !strings.Contains(text, "arca_router_sqlite_status_available 0\n") || strings.Contains(text, "sqlite_history_revisions") || strings.Contains(text, err.Error()) {
				t.Fatal("failed scrape exposed partial data or error")
			}
			continue
		}
		for _, want := range []string{"# TYPE arca_router_sqlite_gc_deleted_total counter", "# TYPE arca_router_sqlite_history_revisions gauge", "arca_router_sqlite_history_revisions 7", "arca_router_sqlite_checkpoint_copied 29", "arca_router_sqlite_checkpoint_frames 48"} {
			if !strings.Contains(text, want+"\n") {
				t.Errorf("missing %s", want)
			}
		}
	}
}

func TestGrafanaQueriesUseExportedMetrics(t *testing.T) {
	data, err := os.ReadFile("../../observability/grafana/arca-routerd-dashboard.json")
	if err != nil {
		t.Fatal(err)
	}
	var dash struct {
		Panels []struct {
			Title   string
			Targets []struct{ Expr string }
		}
	}
	if err := json.Unmarshal(data, &dash); err != nil {
		t.Fatal(err)
	}
	source := metricsSource{
		frr: fakeBGPMonitor{},
		vpp: fakeVPPReconciliationSource{recovery: sbvpp.RecoveryStatus{
			LastRestore: time.Now(), LastPIDToRestore: time.Second,
		}},
	}
	rec := httptest.NewRecorder()
	source.handleMetrics(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	exported := map[string]bool{}
	for line := range strings.SplitSeq(rec.Body.String(), "\n") {
		if strings.HasPrefix(line, "arca_router") {
			key, _, _ := strings.Cut(line, " ")
			name, _, _ := strings.Cut(key, "{")
			exported[name] = true
		}
	}
	metric := regexp.MustCompile(`\barca_router\w+`)
	for _, panel := range dash.Panels {
		for _, target := range panel.Targets {
			for _, name := range metric.FindAllString(target.Expr, -1) {
				if !exported[name] {
					t.Errorf("%s: no sample for %s in /metrics", panel.Title, name)
				}
			}
		}
	}
}

type fakeVPPReconciliationSource struct {
	status   sbvpp.LCPReconciliationStatus
	qos      sbvpp.QoSCapabilityStatus
	recovery sbvpp.RecoveryStatus
}

func (s fakeVPPReconciliationSource) RecoveryStatus() sbvpp.RecoveryStatus {
	return s.recovery
}

func TestRecoveryMetrics(t *testing.T) {
	scrape := func(source metricsSource) string {
		t.Helper()
		rec := httptest.NewRecorder()
		source.handleMetrics(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if rec.Code != http.StatusOK {
			t.Fatal(rec.Code)
		}
		return rec.Body.String()
	}
	const prefix = "arca_router_vpp_"
	if strings.Contains(scrape(metricsSource{}), prefix+"process_exits_total") {
		t.Fatal("reported recovery without a VPP source")
	}
	initial := scrape(metricsSource{vpp: fakeVPPReconciliationSource{}})
	if strings.Contains(initial, prefix+"last_pid_to_restore_seconds") ||
		!strings.Contains(initial, prefix+"last_restore_timestamp_seconds 0\n") {
		t.Fatal("incorrect initial restore measurements")
	}
	source := metricsSource{vpp: fakeVPPReconciliationSource{recovery: sbvpp.RecoveryStatus{
		ProcessExits: 2, APITimeouts: 3, ReplayFailures: 4, ReplaySuccesses: 1,
		LastRestore: time.Unix(1700000300, 0), LastPIDToRestore: 123456 * time.Microsecond,
	}}}
	for range 2 {
		body := scrape(source)
		for name, value := range map[string]string{
			"process_exits_total": "2", "api_timeouts_total": "3",
			"replay_failures_total": "4", "replay_successes_total": "1",
			"last_restore_timestamp_seconds": "1700000300", "last_pid_to_restore_seconds": "0.123456",
		} {
			kind := "gauge"
			if strings.HasSuffix(name, "_total") {
				kind = "counter"
			}
			if strings.Count(body, "# TYPE "+prefix+name+" "+kind+"\n") != 1 ||
				strings.Count(body, "\n"+prefix+name+" "+value+"\n") != 1 {
				t.Errorf("unexpected type or sample for %s", name)
			}
		}
	}
}

func (s fakeVPPReconciliationSource) LCPReconciliationStatus() sbvpp.LCPReconciliationStatus {
	return s.status
}

func (s fakeVPPReconciliationSource) QoSCapabilityStatus() sbvpp.QoSCapabilityStatus {
	return s.qos
}

type fakeConfigSyncRuntimeSource struct {
	status configSyncStatus
}

func (s fakeConfigSyncRuntimeSource) ConfigSyncStatus() configSyncStatus {
	return s.status
}

type fakeFRRVRRPSource struct {
	vrrpStatus sbfrr.VRRPOperationalStatus
	bfdStatus  sbfrr.BFDOperationalStatus
}

type fakeBGPMonitor struct {
	fakeFRRVRRPSource
	started, stopped chan struct{}
}

func (m fakeBGPMonitor) RunBGPMonitor(ctx context.Context) {
	close(m.started)
	<-ctx.Done()
	close(m.stopped)
}

func (m fakeBGPMonitor) BGPStatus() sbfrr.BGPStatus {
	return sbfrr.BGPStatus{
		{Configured: 1, Available: true, Established: 1, LastSuccess: time.Unix(123, 0)},
		{Configured: 2, LastSuccess: time.Unix(111, 0)},
	}
}

func TestBGPMonitorListenerLifecycle(t *testing.T) {
	monitor := fakeBGPMonitor{started: make(chan struct{}), stopped: make(chan struct{})}
	source := metricsSource{frr: monitor}
	errs, stop, err := startMetricsServerWithShutdown(t.Context(), "127.0.0.1:0", source, testDaemonLogger())
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-monitor.started:
	case <-time.After(3 * time.Second):
		t.Fatal("sampler did not start")
	}
	for range 2 {
		rec := httptest.NewRecorder()
		source.handleMetrics(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		body := rec.Body.String()
		for _, sample := range []string{
			`configured_peers{family="ipv6"} 2`, `available{family="ipv6"} 0`,
			`last_success_timestamp_seconds{family="ipv6"} 111`,
			`established_peers{family="ipv4"} 1`, `received_prefixes{family="ipv4"} 0`,
		} {
			if !strings.Contains(body, "arca_router_frr_bgp_"+sample+"\n") {
				t.Errorf("missing %s", sample)
			}
		}
		for _, name := range []string{"received_prefixes", "established_peers"} {
			if strings.Contains(body, "arca_router_frr_bgp_"+name+`{family="ipv6"}`) {
				t.Errorf("reported unavailable series %s", name)
			}
		}
	}
	if err := stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-monitor.stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("sampler outlived listener")
	}
	if err := <-errs; err != nil {
		t.Fatal(err)
	}
}

func (s fakeFRRVRRPSource) VRRPOperationalStatus() sbfrr.VRRPOperationalStatus {
	return s.vrrpStatus
}

func (s fakeFRRVRRPSource) BFDOperationalStatus() sbfrr.BFDOperationalStatus {
	return s.bfdStatus
}

func TestNewObservabilityHTTPServerSetsTimeouts(t *testing.T) {
	srv := newObservabilityHTTPServer(http.NewServeMux())

	if srv.ReadHeaderTimeout != observabilityReadHeaderTimeout {
		t.Fatalf("ReadHeaderTimeout = %v, want %v", srv.ReadHeaderTimeout, observabilityReadHeaderTimeout)
	}
	if srv.ReadTimeout != observabilityReadTimeout {
		t.Fatalf("ReadTimeout = %v, want %v", srv.ReadTimeout, observabilityReadTimeout)
	}
	if srv.WriteTimeout != observabilityWriteTimeout {
		t.Fatalf("WriteTimeout = %v, want %v", srv.WriteTimeout, observabilityWriteTimeout)
	}
	if srv.IdleTimeout != observabilityIdleTimeout {
		t.Fatalf("IdleTimeout = %v, want %v", srv.IdleTimeout, observabilityIdleTimeout)
	}
}

func TestEffectiveMetricsListenUsesFlagOverride(t *testing.T) {
	cfg := model.NewRouterConfig()
	cfg.System = &model.SystemConfig{
		Services: &model.SystemServicesConfig{
			Prometheus: &model.PrometheusConfig{
				Enabled:       true,
				ListenAddress: "127.0.0.1",
				Port:          9090,
			},
		},
	}

	got := effectiveMetricsListen(":19090", model.NewSnapshot(cfg, 1, "test", "test"))
	if got != ":19090" {
		t.Fatalf("effectiveMetricsListen() = %q, want %q", got, ":19090")
	}
}

func TestEffectiveMetricsListenUsesConfig(t *testing.T) {
	cfg := model.NewRouterConfig()
	cfg.System = &model.SystemConfig{
		Services: &model.SystemServicesConfig{
			Prometheus: &model.PrometheusConfig{
				Enabled:       true,
				ListenAddress: "127.0.0.1",
				Port:          9090,
			},
		},
	}

	got := effectiveMetricsListen("", model.NewSnapshot(cfg, 1, "test", "test"))
	if got != "127.0.0.1:9090" {
		t.Fatalf("effectiveMetricsListen() = %q, want %q", got, "127.0.0.1:9090")
	}
}

func TestEffectiveMetricsListenUsesConfigDefaults(t *testing.T) {
	cfg := model.NewRouterConfig()
	cfg.System = &model.SystemConfig{
		Services: &model.SystemServicesConfig{
			Prometheus: &model.PrometheusConfig{Enabled: true},
		},
	}

	got := effectiveMetricsListen("", model.NewSnapshot(cfg, 1, "test", "test"))
	if got != "127.0.0.1:9090" {
		t.Fatalf("effectiveMetricsListen() = %q, want %q", got, "127.0.0.1:9090")
	}
}

func TestMetricsEndpointExportsRouterMetrics(t *testing.T) {
	eng := engine.NewEngine(nil, slog.Default())
	cfg := model.NewRouterConfig()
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

	req := httptest.NewRequest("GET", "/metrics", nil)
	rec := httptest.NewRecorder()
	metricsSource{
		startedAt: time.Now(),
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
				Transitions: sbfrr.VRRPTransitions{
					ToMaster: 3, ToBackup: 2,
					LastMaster: time.Unix(1700000290, 0), LastBackup: time.Unix(1700000280, 0),
				},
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
			LastRun:         time.Unix(1700000000, 0),
			PairCount:       2,
			Inconsistencies: []string{"Interface 7 exists in VPP but not in cache"},
		}, qos: sbvpp.QoSCapabilityStatus{
			LastCheck: time.Unix(1700000500, 0),
			Capabilities: pkgvpp.QoSCapabilities{
				MetadataBinding:     true,
				QueueScheduler:      false,
				Policer:             false,
				OperationalCounters: false,
				Diagnostics:         []string{"scheduler api unavailable"},
			},
		}},
	}.handleMetrics(rec, req)

	body, err := io.ReadAll(rec.Result().Body)
	if err != nil {
		t.Fatalf("ReadAll() error = %v", err)
	}
	text := string(body)
	for _, want := range []string{
		"arca_routerd_up 1",
		"arca_router_config_version 42",
		"# TYPE arca_routerd_go_heap_live_bytes gauge\narca_routerd_go_heap_live_bytes ",
		"# TYPE arca_routerd_go_gc_cycles_total counter\narca_routerd_go_gc_cycles_total ",
		"# TYPE arca_routerd_go_goroutines gauge\narca_routerd_go_goroutines ",
		"arca_router_config_sync_etcd_enabled 1",
		"arca_router_config_sync_etcd_healthy 1",
		"arca_router_config_sync_etcd_revision 123",
		"arca_router_config_sync_running_revision 120",
		"arca_router_config_sync_error 0",
		"arca_router_config_sync_last_check_timestamp_seconds 1700000100",
		"arca_router_config_sync_last_apply_timestamp_seconds 1700000200",
		"arca_router_cluster_enabled 1",
		"arca_router_cluster_nodes 2",
		"arca_router_cluster_sync_etcd_configured 1",
		"arca_router_cluster_sync_aligned 1",
		"arca_router_overlay_evpn_configured 1",
		"arca_router_overlay_evpn_vnis 2",
		"arca_router_overlay_evpn_l2_vnis 1",
		"arca_router_overlay_evpn_l3_vnis 1",
		"arca_router_overlay_evpn_multicast_vnis 1",
		"arca_router_ha_configured 1",
		"arca_router_ha_converged 0",
		"arca_router_ha_vrrp_groups 1",
		"arca_router_ha_convergence_issues 1",
		"arca_router_frr_vrrp_configured_groups 1",
		"arca_router_frr_vrrp_observed_groups 1",
		"arca_router_frr_vrrp_active_groups 1",
		"arca_router_frr_vrrp_issues 0",
		"arca_router_frr_vrrp_error 0",
		"arca_router_frr_vrrp_last_check_timestamp_seconds 1700000300",
		"arca_router_frr_vrrp_master_transitions_total 3",
		"arca_router_frr_vrrp_backup_transitions_total 2",
		"arca_router_frr_vrrp_last_master_transition_timestamp_seconds 1700000290",
		"arca_router_frr_vrrp_last_backup_transition_timestamp_seconds 1700000280",
		"arca_router_frr_bfd_configured_peers 1",
		"arca_router_frr_bfd_observed_peers 1",
		"arca_router_frr_bfd_up_peers 1",
		"arca_router_frr_bfd_down_peers 0",
		"arca_router_frr_bfd_session_down_events 2",
		"arca_router_frr_bfd_rx_fail_packets 1",
		"arca_router_frr_bfd_issues 0",
		"arca_router_frr_bfd_error 0",
		"arca_router_frr_bfd_last_check_timestamp_seconds 1700000400",
		"arca_router_vpp_lcp_pairs 2",
		"arca_router_vpp_lcp_inconsistencies 1",
		"arca_router_vpp_lcp_reconcile_error 0",
		"arca_router_vpp_lcp_last_reconcile_timestamp_seconds 1700000000",
		"arca_router_class_of_service_configured 1",
		"arca_router_class_of_service_forwarding_classes 2",
		"arca_router_class_of_service_traffic_control_profiles 1",
		"arca_router_class_of_service_interface_bindings 1",
		"arca_router_class_of_service_intent_only 1",
		"arca_router_class_of_service_metadata_binding_supported 1",
		"arca_router_class_of_service_queue_scheduler_supported 0",
		"arca_router_class_of_service_policer_supported 0",
		"arca_router_class_of_service_counters_supported 0",
		"arca_router_class_of_service_capability_error 0",
		"arca_router_class_of_service_capability_last_check_timestamp_seconds 1700000500",
		"arca_router_netconf_listening 0",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("/metrics missing %q:\n%s", want, text)
		}
	}
}

func TestHAConvergenceIncludesConfiguredBFDStatus(t *testing.T) {
	now := time.Unix(1700000500, 0)
	cfg := testHAConvergenceConfig()
	metrics := testConvergedHAMetrics(now)
	metrics.FRRBFDLastRun = now
	metrics.FRRBFDConfiguredPeers = 1
	metrics.FRRBFDObservedPeers = 1
	metrics.FRRBFDDownPeers = 1

	applyHAConvergenceStatus(&metrics, cfg, true)

	if !metrics.HAConfigured {
		t.Fatal("HAConfigured = false, want true")
	}
	if metrics.HAConverged {
		t.Fatal("HAConverged = true, want false when a configured BFD peer is down")
	}
	if !containsString(metrics.HAIssues, "FRR BFD status has down peers") {
		t.Fatalf("HAIssues = %#v, want BFD down peer issue", metrics.HAIssues)
	}
}

func TestHAConvergenceIgnoresUnconfiguredBFDStatus(t *testing.T) {
	now := time.Unix(1700000500, 0)
	cfg := testHAConvergenceConfig()
	metrics := testConvergedHAMetrics(now)

	applyHAConvergenceStatus(&metrics, cfg, true)

	if !metrics.HAConfigured || !metrics.HAConverged {
		t.Fatalf("HA status = configured %v converged %v issues %#v, want converged without configured BFD", metrics.HAConfigured, metrics.HAConverged, metrics.HAIssues)
	}
	if len(metrics.HAIssues) != 0 {
		t.Fatalf("HAIssues = %#v, want none", metrics.HAIssues)
	}
}

func testHAConvergenceConfig() *model.RouterConfig {
	cfg := model.NewRouterConfig()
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
	}
	return cfg
}

func testConvergedHAMetrics(now time.Time) routerMetrics {
	return routerMetrics{
		ClusterNodeCount:        2,
		ClusterEtcdSync:         true,
		ClusterSyncAligned:      true,
		ConfigSyncEnabled:       true,
		ConfigSyncHealthy:       true,
		FRRVRRPLastRun:          now,
		FRRVRRPConfiguredGroups: 1,
		FRRVRRPObservedGroups:   1,
		FRRVRRPActiveGroups:     1,
		VPPLCPReconcileLastRun:  now,
		VPPLCPPairs:             1,
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
