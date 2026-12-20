package netconf

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/akam1o/arca-router/pkg/config"
	"github.com/akam1o/arca-router/pkg/datastore"
)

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
