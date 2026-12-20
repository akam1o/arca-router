package main

import (
	"context"
	"flag"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	nbgrpc "github.com/akam1o/arca-router/internal/northbound/grpc"
	sbfrr "github.com/akam1o/arca-router/internal/southbound/frr"
	sbvpp "github.com/akam1o/arca-router/internal/southbound/vpp"
)

func TestDashboardHealthTransitions(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	s := webStatus{}
	s.NETCONF.Listening = true
	s.Cluster.Enabled, s.Cluster.EtcdSyncConfigured = true, true
	s.ConfigSync.Enabled = true
	s.ConfigSync.RunningRevision = 1 << 34
	s.HA.Configured = true
	s.ClassOfService.Configured, s.ClassOfService.IntentOnly = true, true
	s.FRR.VRRP.ConfiguredGroups, s.FRR.VRRP.ActiveGroups = 1, 1
	s.FRR.BFD.ObservedPeers, s.FRR.BFD.UpPeers = 1, 1
	view := func() webIndexData { return newWebIndexData(s, now, "", nil) }
	d := view()
	if d.NETCONFState != "Listening" || d.ClusterState != "Enabled" || d.ClusterSyncAlignment != "Mismatch" || d.ConfigSyncRevision != "17179869184" || d.ClassOfServiceClass != "neutral" || d.FRRBFDUpPeers != "1/1" {
		t.Fatal("incorrect cluster or service summary")
	}
	if d.ConfigSyncState != "Unknown" || d.FRRVRRPState != "Unknown" || d.FRRBFDState != "Unknown" || d.VPPLCPState != "Unknown" {
		t.Fatal("reported health before first check")
	}
	s.ConfigSync.Healthy, s.Cluster.SyncAligned, s.HA.Converged = true, true, true
	s.ClassOfService.IntentOnly = false
	stamp := now.Format(time.RFC3339)
	s.FRR.BFD.LastCheck, s.FRR.VRRP.LastCheck, s.VPP.LCP.LastReconcile = stamp, stamp, stamp
	d = view()
	if d.ConfigSyncState != "Healthy" || d.ClusterSyncAlignment != "Aligned" || d.HAState != "Converged" || d.FRRVRRPState != "Converged" || d.FRRBFDState != "Converged" || d.VPPLCPState != "Consistent" || d.ClassOfServiceClass != "ok" {
		t.Fatal("healthy check not reflected")
	}
	s.ConfigSync.LastError = "sync delayed"
	s.FRR.BFD.ConfiguredPeers, s.FRR.BFD.DownPeers = 2, 1
	s.FRR.BFD.Peers = []webBFDPeerStats{{Peer: "192.0.2.1", Up: true, Status: "up"}, {Peer: "192.0.2.2", Interface: "eth1", VRF: "blue", SessionDownEvents: 3, RxFailPackets: 4}}
	s.FRR.VRRP.ConfiguredGroups = 2
	s.FRR.VRRP.Groups = []webVRRPGroupStats{{Interface: "eth0", ID: 1, Active: true, State: "Master"}, {Interface: "eth1", ID: 2}}
	s.VPP.LCP.InconsistencyCount = 1
	d = view()
	if d.ConfigSyncState != "Error" || d.FRRVRRPState != "Issues" || d.FRRBFDState != "Issues" || d.VPPLCPState != "Mismatch" || d.FRRBFDUpPeers != "1/2" || d.FRRVRRPActiveGroups != "1/2" {
		t.Fatal("partial outage not reflected")
	}
	if g := d.FRRVRRPGroups; len(g) != 2 || g[0].StateClass != "ok" || g[1].State != "unknown" || g[1].Label != "eth1 vrid 2" || g[1].StateClass != "warn" {
		t.Errorf("groups: %+v", g)
	}
	if p := d.FRRBFDPeers; len(p) != 2 || p[0].StateClass != "ok" || p[1].State != "unknown" || p[1].Label != "bfd 192.0.2.2 eth1 vrf blue" || p[1].Counters != "down 3 / rx-fail 4" {
		t.Errorf("peers: %+v", p)
	}
	s.VPP.LCP.LastError = "timeout"
	if view().VPPLCPState != "Check failed" {
		t.Error("stale mismatch masked failure")
	}
	for seconds, want := range map[float64]string{-1: "0m", 3599: "59m", 3600: "1h 0m", 90000: "1d 1h"} {
		if got := formatWebUptime(seconds); got != want {
			t.Errorf("%v seconds: %s", seconds, got)
		}
	}
}

func TestManagementStatusSnapshots(t *testing.T) {
	at := time.Unix(1700000000, 0).UTC()
	vpp := fakeVPPReconciliationSource{status: sbvpp.LCPReconciliationStatus{
		LastRun: at, PairCount: 2, Inconsistencies: []string{"missing pair"},
	}}
	frr := fakeFRRVRRPSource{bfdStatus: sbfrr.BFDOperationalStatus{
		LastRun: at, ConfiguredPeers: 2, DownPeers: 1, Issues: []string{"peer down"},
	}}
	lcp := newGRPCLCPReconciliationSource(vpp).LCPReconciliationInfo()
	ha := newGRPCHAStatusSource(metricsSource{vpp: vpp, frr: frr}).HAStatusInfo()
	vpp.status.Inconsistencies[0] = "updated"
	frr.bfdStatus.Issues[0] = "updated"
	if lcp.PairCount != 2 || len(lcp.Inconsistencies) != 1 || lcp.Inconsistencies[0] != "missing pair" {
		t.Fatalf("LCP snapshot: %+v", lcp)
	}
	if ha.FRRBFDDownPeers != 1 || !ha.FRRBFDLastCheck.Equal(at) || ha.VPPLCPPairs != 2 ||
		len(ha.FRRBFDIssues) != 1 || ha.FRRBFDIssues[0] != "peer down" ||
		len(ha.VPPLCPInconsistencies) != 1 || ha.VPPLCPInconsistencies[0] != "missing pair" {
		t.Fatalf("HA snapshot: %+v", ha)
	}
}

func TestManagementWebHealthViews(t *testing.T) {
	peers := webBFDPeerViews([]webBFDPeerStats{
		{Peer: "192.0.2.1", Interface: "ge-0/0/0", VRF: "blue", SessionDownEvents: 2, RxFailPackets: 3},
		{Peer: "192.0.2.2", Up: true, Status: "up"},
	})
	if len(peers) != 2 || peers[0].Label != "bfd 192.0.2.1 ge-0/0/0 vrf blue" || peers[0].State != "unknown" ||
		peers[0].StateClass != "warn" || peers[0].Counters != "down 2 / rx-fail 3" ||
		peers[1].StateClass != "ok" || peers[1].Counters != "" {
		t.Fatalf("BFD summary: %+v", peers)
	}
	groups := webVRRPGroupViews([]webVRRPGroupStats{{Interface: "eth0", ID: 3}, {Active: true, State: "master"}})
	if len(groups) != 2 || groups[0].Label != "eth0 vrid 3" || groups[0].State != "unknown" ||
		groups[0].StateClass != "warn" || groups[1].StateClass != "ok" {
		t.Fatalf("VRRP summary: %+v", groups)
	}
}

func daemonTestFlags(args ...string) *daemonFlags {
	oldFlags, oldArgs := flag.CommandLine, os.Args
	defer func() { flag.CommandLine, os.Args = oldFlags, oldArgs }()
	flag.CommandLine = flag.NewFlagSet("arca-routerd", flag.PanicOnError)
	os.Args = append([]string{"arca-routerd"}, args...)
	return parseFlags()
}

func managementRuntime(t *testing.T, f *daemonFlags) *daemonRuntime {
	t.Helper()
	st, lock, cfg, err := openConfigStore(f)
	if err != nil {
		t.Fatal(err)
	}
	r := &daemonRuntime{configStore: st, processLock: lock, datastoreConfig: cfg, engine: engine.NewEngine(nil, slog.Default())}
	t.Cleanup(func() { r.Close(testDaemonLogger()) })
	r.engine.InitializeRunning(&model.RouterConfig{System: &model.SystemConfig{HostName: "edge"}}, 1)
	return r
}

func TestDaemonManagementStartup(t *testing.T) {
	// Keep the Unix socket path below the sockaddr_un limit on macOS.
	dir, err := os.MkdirTemp("/tmp", "arca-mgmt-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	f := daemonTestFlags("--datastore", filepath.Join(dir, "config.db"), "--grpc-socket", filepath.Join(dir, "grpc.sock"),
		"--datastore-max-configurations=0", "--log-level=debug")
	if parseLogLevel(f.logLevel) != slog.LevelDebug || !f.netconfXPath || f.frrApplyMode != "file" {
		t.Fatal("unexpected daemon defaults or log level")
	}
	r := managementRuntime(t, f)
	if st, lock, _, err := openConfigStore(f); err == nil {
		_ = st.Close()
		_ = lock.Close()
		t.Fatal("second daemon opened the same SQLite file")
	}
	log := testDaemonLogger()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	plane, err := startDaemonManagementPlane(ctx, f, r, log)
	if err != nil {
		t.Fatal(err)
	}
	defer plane.Stop(log)
	client, err := nbgrpc.Dial(f.grpcSocket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	info, err := client.GetSystemInfo(ctx)
	if err != nil || info.Hostname != "edge" {
		t.Fatalf("system info: %+v, %v", info, err)
	}
	db, err := client.GetDatabaseStatus(ctx)
	if err != nil || db.Schema != 3 || !db.StartupOverride || db.MaxConfigurations != 0 {
		t.Fatalf("explicit unlimited retention: %+v, %v", db, err)
	}
	cancel()
	if err := plane.Wait(ctx, log); err != nil {
		t.Fatal(err)
	}
}

func TestManagementStartupUnwindsListeners(t *testing.T) {
	f := &daemonFlags{datastorePath: filepath.Join(t.TempDir(), "config.db"), webListen: "0.0.0.0:0"}
	r := managementRuntime(t, f)
	dir, err := os.MkdirTemp("/tmp", "arca-fail-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	f.grpcSocket = filepath.Join(dir, "api.sock")
	plane, err := startDaemonManagementPlane(t.Context(), f, r, testDaemonLogger())
	if err == nil {
		plane.Stop(testDaemonLogger())
		t.Fatal("accepted public plaintext web endpoint")
	}
	if !strings.Contains(err.Error(), "loopback") {
		t.Fatal(err)
	}
	if _, err := os.Lstat(f.grpcSocket); !os.IsNotExist(err) {
		t.Fatalf("gRPC socket left after startup failure: %v", err)
	}
}

func TestReconcileManagementServices(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const loopback = "127.0.0.1:0"
	f := &daemonFlags{
		datastorePath: filepath.Join(dir, "router.db"), hostKeyPath: filepath.Join(dir, "hostkey"),
		userDBPath: filepath.Join(dir, "users.db"), netconfListen: loopback,
		metricsListen: loopback, webListen: loopback, snmpListen: loopback, snmpCommunity: "monitoring-ro",
	}
	r := managementRuntime(t, f)
	log := testDaemonLogger()
	// Drive reconciliation explicitly instead of racing the periodic ticker.
	p := &daemonManagementPlane{endpointErr: make(chan error, 4), deps: &managementPlaneDeps{
		ctx: t.Context(), flags: f, runtime: r, log: log, source: metricsSource{engine: r.engine},
	}}
	defer p.Stop(log)
	if err := p.reconcile(true); err != nil {
		t.Fatal(err)
	}
	nc := p.currentNETCONFServer()
	if nc == nil || nc.HealthCheck() != nil || p.metricsStop == nil || p.webStop == nil || p.snmpStop == nil {
		t.Fatal("management services did not start")
	}
	// Ignore edits until the running revision changes.
	f.webListen = "0.0.0.0:0"
	if err := p.reconcile(false); err != nil || p.webListen != loopback {
		t.Fatalf("same revision restarted web endpoint: %v", err)
	}
	r.engine.InitializeRunning(&model.RouterConfig{}, 2)
	if err := p.reconcile(false); err != nil || p.webStop != nil || p.currentNETCONFServer() != nc || p.metricsStop == nil {
		t.Fatalf("failed web update affected other services: %v", err)
	}
	f.webListen, f.metricsListen, f.netconfListen, f.snmpListen = loopback, "", "", ""
	r.engine.InitializeRunning(&model.RouterConfig{}, 3)
	if err := p.reconcile(false); err != nil || p.webStop == nil || p.metricsStop != nil || p.snmpStop != nil || p.currentNETCONFServer() != nil {
		t.Fatalf("next revision did not recover web and stop disabled services: %v", err)
	}
	if nc.HealthCheck() == nil {
		t.Fatal("disabled NETCONF server still healthy")
	}
	if _, err := r.configStore.DatabaseSource().SQLiteStatus(t.Context()); err != nil {
		t.Fatalf("stopping NETCONF closed shared datastore: %v", err)
	}
	p.Stop(log)
	r.engine.InitializeRunning(&model.RouterConfig{}, 4)
	if err := p.reconcile(false); err != nil || p.webStop != nil {
		t.Fatalf("reconciliation restarted stopped plane: %v", err)
	}
}

func TestNETCONFConfigUsersSnapshot(t *testing.T) {
	if len(netconfConfigUsers(nil)) != 0 {
		t.Fatal("missing snapshot returned users")
	}
	user := &model.UserConfig{Role: "read-only", Password: "hash", SSHKey: "key"}
	snap := &model.ConfigSnapshot{Config: &model.RouterConfig{Security: &model.SecurityConfig{
		Users: map[string]*model.UserConfig{"reader": user, "removed": nil},
	}}}
	users := netconfConfigUsers(snap)
	user.Role = "admin"
	got := users["reader"]
	if len(users) != 1 || got.Role != "read-only" || got.PasswordHash != "hash" || got.SSHKey != "key" {
		t.Fatal("incorrect NETCONF user snapshot")
	}
}

func TestHealthProbeMethods(t *testing.T) {
	for _, tc := range []struct {
		method string
		code   int
		body   string
	}{{"GET", http.StatusOK, "ok\n"}, {"HEAD", http.StatusOK, ""}, {"POST", http.StatusMethodNotAllowed, "method not allowed\n"}} {
		rec := httptest.NewRecorder()
		metricsSource{}.handleHealthz(rec, httptest.NewRequest(tc.method, "/healthz", nil))
		if rec.Code != tc.code || rec.Body.String() != tc.body {
			t.Errorf("%s: status %d body %q", tc.method, rec.Code, rec.Body.String())
		}
	}
}
