package netconf

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/akam1o/arca-router/pkg/config"
	"github.com/akam1o/arca-router/pkg/datastore"
)

func TestNETCONFHealthDuringSessionPressure(t *testing.T) {
	cfg, _ := testSSHServerConfig(t, "127.0.0.1:0")
	cfg.MaxSessions = 1
	s, err := NewSSHServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Stop() })
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	check := func(want string) {
		t.Helper()
		err := s.HealthCheck()
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Fatalf("health: %v, want %q", err, want)
		}
	}
	check("")
	s.sessionMgr.Create("alice", RoleOperator, nil, nil)
	check("")
	extra := s.sessionMgr.Create("bob", RoleOperator, nil, nil)
	check("exceeds max sessions")
	if err := s.sessionMgr.CloseSession(extra.ID); err != nil {
		t.Fatal(err)
	}
	check("")
	if err := s.userDB.Close(); err != nil {
		t.Fatal(err)
	}
	check("user database unhealthy")
}

func TestNETCONFDatastoreSettings(t *testing.T) {
	cfg := &SSHConfig{DatastorePath: "fallback.db", DatastoreConfig: &datastore.Config{Backend: datastore.BackendSQLite}}
	got := netconfDatastoreConfig(cfg)
	if got.SQLitePath != "fallback.db" || cfg.DatastoreConfig.SQLitePath != "" {
		t.Fatal("fallback modified caller configuration")
	}
	cfg.DatastoreConfig.SQLitePath = "explicit.db"
	if netconfDatastoreConfig(cfg).SQLitePath != "explicit.db" {
		t.Fatal("ignored explicit path")
	}
}

func TestOperationalPredicates(t *testing.T) {
	parse := func(path string) *XPathFilter {
		t.Helper()
		f, err := ParseXPathFilter(path)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	instances := []RoutingInstanceOperationalState{
		{Name: "blue", InstanceType: "vrf", RouteDistinguisher: "65000:1", IPv4TableID: 12, IPv6TableID: 34,
			ImportTargets: []string{"65000:2", "65000:3"}, ExportTargets: []string{"65000:4"},
			ImportPolicies: []string{"import-blue"}, ExportPolicies: []string{"export-blue"}, Interfaces: []string{"eth0.1", "eth0.2"}},
		{Name: "red", InstanceType: "virtual-router", Interfaces: []string{"eth0.3"}},
	}
	for key, value := range map[string]string{"instance-type": "vrf", "route-distinguisher": "65000:1", "ipv4-table-id": "12", "ipv6-table-id": "34", "import-target": "65000:3", "export-target": "65000:4", "import-policy": "import-blue", "export-policy": "export-blue", "interface": "eth0.2"} {
		f := parse("/state/routing-instances/instance[" + key + "='" + value + "']")
		if got := filterRoutingInstanceOperationalStates(instances, f); len(got) != 1 || got[0].Name != "blue" {
			t.Errorf("%s selected %+v", key, got)
		}
	}
	// Both predicates must match the same row.
	if got := filterRoutingInstanceOperationalStates(instances, parse("/state/routing-instances/instance[name='red'][interface='eth0.2']")); len(got) != 0 {
		t.Fatal(got)
	}
	routes := []RouteOperationalState{{Prefix: "192.0.2.0/24", NextHop: "198.51.100.1", Metric: 5, Active: true, Interface: "eth0"}, {Metric: 6}}
	f := parse("/state/routes/route[next-hop='198.51.100.1'][metric='5'][active='true'][interface='eth0']")
	if got := filterRouteOperationalStates(routes, f); len(got) != 1 || got[0].Prefix != "192.0.2.0/24" {
		t.Fatal(got)
	}
	peers := []BGPNeighborOperationalState{{PeerAddress: "192.0.2.1", PeerAS: 4294967295, UptimeSecs: 4294967296, PrefixReceived: 23, PrefixSent: 7}, {PeerAddress: "192.0.2.2"}}
	f = parse("/state/protocols/bgp/neighbor[peer-as='4294967295'][uptime-seconds='4294967296'][prefix-received='23'][prefix-sent='7']")
	if got := filterBGPOperationalNeighbors(peers, f); len(got) != 1 || got[0].PeerAddress != "192.0.2.1" {
		t.Fatal(got)
	}
	neighbors := []OSPFNeighborOperationalState{{RouterID: "192.0.2.1", Address: "fe80::1", Interface: "eth0", State: "Full", Role: "DR", Priority: 5, DeadTimeSecs: 31, UptimeSecs: 70}, {RouterID: "192.0.2.2"}}
	f = parse("/state/protocols/ospf3/neighbor[router-id='192.0.2.1'][address='fe80::1'][interface='eth0'][state='Full'][role='DR'][priority='5'][dead-time-seconds='31'][uptime-seconds='70']")
	if got := filterOSPFOperationalNeighbors(neighbors, f, "ospf3"); len(got) != 1 || got[0].RouterID != "192.0.2.1" {
		t.Fatal(got)
	}
	if got := filterOSPFOperationalNeighbors(neighbors, f, "ospf"); len(got) != 2 {
		t.Fatal("OSPFv3 predicate filtered OSPFv2")
	}
	status := &BFDOperationalState{Peers: []BFDPeerOperationalState{{Peer: "192.0.2.1", LocalAddress: "192.0.2.9", VRF: "blue", Diagnostic: "timeout", RemoteDiagnostic: "none", Observed: true, SessionDownEvents: 3, RxFailPackets: 4}, {Peer: "192.0.2.2"}}}
	f = parse("/state/protocols/bfd/peer[local-address='192.0.2.9'][vrf='blue'][diagnostic='timeout'][remote-diagnostic='none'][observed='true'][up='false'][session-down-events='3'][rx-fail-packets='4']")
	if got := filterBFDOperationalState(status, f); len(got.Peers) != 1 || got.Peers[0].Peer != "192.0.2.1" || len(status.Peers) != 2 {
		t.Fatalf("filtered BFD: %+v", got)
	}
}

func TestDiscardChangesRequiresCandidateOwner(t *testing.T) {
	ctx := t.Context()
	ds, err := datastore.NewSQLiteDatastore(&datastore.Config{Backend: datastore.BackendSQLite, SQLitePath: filepath.Join(t.TempDir(), "config.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ds.Close() }()
	srv := NewServer(ds, nil)
	const rpc = `<rpc message-id="10" xmlns="urn:ietf:params:xml:ns:netconf:base:1.0"><discard-changes/></rpc>`
	for _, id := range []string{"session-1", "session-2"} {
		if err := ds.SaveCandidate(ctx, id, "set system host-name edge"); err != nil {
			t.Fatal(err)
		}
	}
	if reply := handleParsedRPC(t, srv, rpc); len(reply.Errors) != 1 || reply.Errors[0].ErrorTag != ErrorTagLockDenied {
		t.Fatalf("unlocked discard: %+v", reply)
	}
	if _, err := ds.GetCandidate(ctx, "session-1"); err != nil {
		t.Fatalf("rejected discard lost candidate: %v", err)
	}
	if err := ds.AcquireLock(ctx, &datastore.LockRequest{Target: datastore.LockTargetCandidate, SessionID: "session-1", User: "alice"}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if reply := handleParsedRPC(t, srv, rpc); reply.OK == nil || len(reply.Errors) != 0 {
			t.Fatalf("owner discard: %+v", reply)
		}
	}
	var de *datastore.Error
	if _, err := ds.GetCandidate(ctx, "session-1"); !errors.As(err, &de) || de.Code != datastore.ErrCodeNotFound {
		t.Fatalf("discarded candidate: %v", err)
	}
	if _, err := ds.GetCandidate(ctx, "session-2"); err != nil {
		t.Fatalf("discard affected other session: %v", err)
	}
}

func TestSessionExpiryReleasesOnlyExpiredLocks(t *testing.T) {
	store := &recordingLockReleaser{}
	sm := newTestSessionManager(store)
	defer sm.CloseAll()
	idle := sm.Create("idle", RoleOperator, nil, nil)
	absolute := sm.Create("absolute", RoleOperator, nil, nil)
	active := sm.Create("active", RoleOperator, nil, nil)
	idle.LastUsed = time.Now().Add(-2 * time.Hour)
	absolute.CreatedAt = time.Now().Add(-25 * time.Hour)
	idle.AddLock("candidate")
	absolute.AddLock("running")
	for range 2 {
		sm.cleanupExpiredSessions(t.Context())
	}
	if sm.Count() != 1 || store.releaseCount() != 2 {
		t.Fatalf("active sessions %d, releases %d", sm.Count(), store.releaseCount())
	}
	for _, expired := range []*NETCONFSession{idle, absolute} {
		if _, ok := sm.GetByNumericID(expired.NumericID); ok || len(expired.GetLocks()) != 0 {
			t.Errorf("stale session %s", expired.Username)
		}
	}
	if _, ok := sm.Get(active.ID); !ok {
		t.Fatal("active session lost")
	}
}

func TestMergeRetainsUnrelatedServicesAndAreas(t *testing.T) {
	original := &config.Config{
		System:    &config.SystemConfig{HostName: "edge", Services: &config.SystemServicesConfig{WebUI: &config.WebUIConfig{Port: 8080}}},
		Protocols: &config.ProtocolConfig{OSPF: &config.OSPFConfig{RouterID: "192.0.2.1", Areas: map[string]*config.OSPFArea{"0": {AreaID: "0"}}}},
	}
	edit := &config.Config{
		System: &config.SystemConfig{Services: &config.SystemServicesConfig{Prometheus: &config.PrometheusConfig{Port: 9090}, SNMP: &config.SNMPConfig{Port: 161}}},
		Protocols: &config.ProtocolConfig{
			OSPF:  &config.OSPFConfig{Areas: map[string]*config.OSPFArea{"1": {AreaID: "1"}}},
			OSPF3: &config.OSPFConfig{RouterID: "192.0.2.2"},
		},
	}
	got, err := mergeConfigs(original, edit)
	if err != nil {
		t.Fatal(err)
	}
	s := got.System.Services
	if got.System.HostName != "edge" || s.WebUI.Port != 8080 || s.Prometheus.Port != 9090 || s.SNMP.Port != 161 {
		t.Fatal("service merge replaced unrelated configuration")
	}
	p := got.Protocols
	if p.OSPF.RouterID != "192.0.2.1" || p.OSPF.Areas["0"] == nil || p.OSPF.Areas["1"] == nil || p.OSPF3.RouterID != "192.0.2.2" {
		t.Fatal("OSPF merge lost area or mixed protocol versions")
	}
}
