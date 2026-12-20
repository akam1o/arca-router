package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akam1o/arca-router/internal/commitpolicy"
	"github.com/akam1o/arca-router/internal/correlation"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/internal/store"
	pkgconfig "github.com/akam1o/arca-router/pkg/config"
	"github.com/akam1o/arca-router/pkg/datastore"
)

func TestGetLatestSnapshotReturnsNilWhenRunningConfigMissing(t *testing.T) {
	st, err := NewFromPath(filepath.Join(t.TempDir(), "config.db"))
	if err != nil {
		t.Fatalf("NewFromPath() error = %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	snap, err := st.GetLatestSnapshot(context.Background())
	if err != nil {
		t.Fatalf("GetLatestSnapshot() error = %v", err)
	}
	if snap != nil {
		t.Fatalf("GetLatestSnapshot() = %#v, want nil", snap)
	}
}

func TestCleanupEphemeralStateRemovesLocksAndCandidates(t *testing.T) {
	st, err := NewFromPath(filepath.Join(t.TempDir(), "config.db"))
	if err != nil {
		t.Fatalf("NewFromPath() error = %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()

	snap := model.NewSnapshot(&model.RouterConfig{
		System:     &model.SystemConfig{HostName: "router1"},
		Interfaces: map[string]*model.InterfaceConfig{},
	}, 1, "alice", "test")
	if _, err := st.SaveCommit(ctx, snap); err != nil {
		t.Fatalf("SaveCommit() error = %v", err)
	}
	if err := st.Legacy().AcquireLock(ctx, &datastore.LockRequest{
		Target:    datastore.LockTargetCandidate,
		SessionID: "stale-candidate",
		User:      "alice",
	}); err != nil {
		t.Fatalf("AcquireLock(candidate) error = %v", err)
	}
	if err := st.Legacy().SaveCandidate(ctx, "stale-candidate", "set system host-name stale\n"); err != nil {
		t.Fatalf("SaveCandidate() error = %v", err)
	}
	if err := st.Legacy().AcquireLock(ctx, &datastore.LockRequest{
		Target:    datastore.LockTargetRunning,
		SessionID: "stale-running",
		User:      "alice",
	}); err != nil {
		t.Fatalf("AcquireLock(running) error = %v", err)
	}

	if err := st.CleanupEphemeralState(ctx); err != nil {
		t.Fatalf("CleanupEphemeralState() error = %v", err)
	}
	for _, target := range []string{datastore.LockTargetCandidate, datastore.LockTargetRunning} {
		info, err := st.Legacy().GetLockInfo(ctx, target)
		if err != nil {
			t.Fatalf("GetLockInfo(%s) error = %v", target, err)
		}
		if info.IsLocked {
			t.Fatalf("%s lock still held by %q", target, info.SessionID)
		}
	}
	if _, err := st.Legacy().GetCandidate(ctx, "stale-candidate"); !isDatastoreNotFound(err) {
		t.Fatalf("GetCandidate(stale-candidate) error = %v, want not found", err)
	}
	running, err := st.Legacy().GetRunning(ctx)
	if err != nil {
		t.Fatalf("GetRunning() error = %v", err)
	}
	if !strings.Contains(running.ConfigText, "set system host-name router1") {
		t.Fatalf("running config = %q, want original router1 config", running.ConfigText)
	}

	prepared, err := st.PrepareCommit(ctx, model.NewSnapshot(&model.RouterConfig{
		System:     &model.SystemConfig{HostName: "router2"},
		Interfaces: map[string]*model.InterfaceConfig{},
	}, 2, "alice", "after cleanup"))
	if err != nil {
		t.Fatalf("PrepareCommit() after cleanup error = %v", err)
	}
	if _, err := prepared.Commit(ctx); err != nil {
		t.Fatalf("prepared Commit() after cleanup error = %v", err)
	}
}

type policyStore struct {
	datastore.Datastore
	matched bool
}

func (*policyStore) UsesRunningRetention() bool { return true }

func (s *policyStore) Commit(ctx context.Context, req *datastore.CommitRequest) (string, error) {
	c, err := s.GetCandidate(ctx, req.SessionID)
	if err != nil {
		return "", err
	}
	limit, ok := commitpolicy.Match(ctx, c.ConfigText)
	s.matched = ok && limit == 0
	return s.Datastore.Commit(ctx, req)
}

func TestPrepareCommitBindsRetention(t *testing.T) {
	st, err := NewFromPath(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	ds := &policyStore{Datastore: st.ds}
	st.ds = ds
	cfg := model.NewRouterConfig()
	cfg.System = &model.SystemConfig{ConfigurationDatabase: &pkgconfig.ConfigurationDatabase{MaxConfigurations: 0}}
	if _, err := st.SaveCommit(t.Context(), model.NewSnapshot(cfg, 1, "lab", "test")); err != nil || !ds.matched {
		t.Fatalf("policy missing: %v", err)
	}
}

func TestSaveCommitStoresSetCommands(t *testing.T) {
	st, err := NewFromPath(filepath.Join(t.TempDir(), "config.db"), testLegacyTextParserOption())
	if err != nil {
		t.Fatalf("NewFromPath() error = %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	snap := model.NewSnapshot(&model.RouterConfig{
		System:     &model.SystemConfig{HostName: "router1"},
		Interfaces: map[string]*model.InterfaceConfig{},
	}, 1, "alice", "test")
	if _, err := st.SaveCommit(context.Background(), snap); err != nil {
		t.Fatalf("SaveCommit() error = %v", err)
	}

	running, err := st.Legacy().GetRunning(context.Background())
	if err != nil {
		t.Fatalf("GetRunning() error = %v", err)
	}
	if strings.HasPrefix(strings.TrimSpace(running.ConfigText), "{") {
		t.Fatalf("running config stored JSON, want set commands: %q", running.ConfigText)
	}
	if !strings.Contains(running.ConfigText, "set system host-name router1") {
		t.Fatalf("running config = %q, want hostname set command", running.ConfigText)
	}
	if _, err := pkgconfig.NewParser(strings.NewReader(running.ConfigText)).Parse(); err != nil {
		t.Fatalf("stored running config is not parseable set commands: %v", err)
	}

	latest, err := st.GetLatestSnapshot(context.Background())
	if err != nil {
		t.Fatalf("GetLatestSnapshot() error = %v", err)
	}
	if latest == nil || latest.Config == nil || latest.Config.System == nil || latest.Config.System.HostName != "router1" {
		t.Fatalf("latest snapshot = %#v, want router1 config", latest)
	}
	if latest.Version == 0 {
		t.Fatal("latest snapshot version = 0, want initialized version")
	}
	if latest.Hash == ([32]byte{}) {
		t.Fatal("latest snapshot hash is empty")
	}

	commit, err := st.GetCommit(context.Background(), running.CommitID)
	if err != nil {
		t.Fatalf("GetCommit() error = %v", err)
	}
	if commit == nil || commit.Config == nil || commit.Config.System == nil || commit.Config.System.HostName != "router1" {
		t.Fatalf("commit = %#v, want parsed router1 config", commit)
	}
	if !strings.Contains(commit.ConfigText, "set system host-name router1") {
		t.Fatalf("commit config text = %q, want archived set-command text", commit.ConfigText)
	}
}

func TestSaveCommitPropagatesCorrelationIDToAudit(t *testing.T) {
	st, err := NewFromPath(filepath.Join(t.TempDir(), "config.db"))
	if err != nil {
		t.Fatalf("NewFromPath() error = %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	ctx := correlation.WithID(context.Background(), "request-123")
	snap := model.NewSnapshot(&model.RouterConfig{
		System:     &model.SystemConfig{HostName: "router1"},
		Interfaces: map[string]*model.InterfaceConfig{},
	}, 1, "alice", "test")
	if _, err := st.SaveCommit(ctx, snap); err != nil {
		t.Fatalf("SaveCommit() error = %v", err)
	}

	events, err := st.Legacy().ListAuditEvents(context.Background(), &datastore.AuditOptions{Action: "commit"})
	if err != nil {
		t.Fatalf("ListAuditEvents() error = %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("audit events = %d, want 1", len(events))
	}
	if events[0].CorrelationID != "request-123" {
		t.Fatalf("CorrelationID = %q, want request-123", events[0].CorrelationID)
	}
}

func TestAuditLogRejectsUnmarshalableDetails(t *testing.T) {
	st, err := NewFromPath(filepath.Join(t.TempDir(), "config.db"))
	if err != nil {
		t.Fatalf("NewFromPath() error = %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	err = st.AuditLog(context.Background(), &store.AuditEvent{
		User:    "alice",
		Action:  "test",
		Result:  "failure",
		Details: map[string]any{"bad": func() {}},
	})
	if err == nil {
		t.Fatal("AuditLog() error = nil, want marshal error")
	}
	if !strings.Contains(err.Error(), "marshal audit details") {
		t.Fatalf("AuditLog() error = %v, want marshal audit details", err)
	}
}

func TestGetLatestSnapshotRestoresVersionAcrossReopens(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "config.db")
	st, err := NewFromPath(dbPath, testLegacyTextParserOption())
	if err != nil {
		t.Fatalf("NewFromPath() error = %v", err)
	}

	saveSnapshot := func(st *Store, version uint64, hostName, message string) {
		t.Helper()
		snap := model.NewSnapshot(&model.RouterConfig{
			System:     &model.SystemConfig{HostName: hostName},
			Interfaces: map[string]*model.InterfaceConfig{},
		}, version, "alice", message)
		if _, err := st.SaveCommit(ctx, snap); err != nil {
			t.Fatalf("SaveCommit(%s) error = %v", hostName, err)
		}
	}

	saveSnapshot(st, 1, "router1", "first")
	saveSnapshot(st, 2, "router2", "second")
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	reopened, err := NewFromPath(dbPath, testLegacyTextParserOption())
	if err != nil {
		t.Fatalf("NewFromPath(reopen) error = %v", err)
	}
	latest, err := reopened.GetLatestSnapshot(ctx)
	if err != nil {
		t.Fatalf("GetLatestSnapshot() after reopen error = %v", err)
	}
	if latest == nil || latest.Config == nil || latest.Config.System == nil {
		t.Fatalf("latest snapshot after reopen = %#v, want config", latest)
	}
	if latest.Version != 2 {
		t.Fatalf("latest snapshot version after reopen = %d, want 2", latest.Version)
	}
	if latest.Config.System.HostName != "router2" {
		t.Fatalf("latest hostname after reopen = %q, want router2", latest.Config.System.HostName)
	}

	saveSnapshot(reopened, latest.Version+1, "router3", "third")
	if err := reopened.Close(); err != nil {
		t.Fatalf("Close(reopened) error = %v", err)
	}

	reopenedAgain, err := NewFromPath(dbPath, testLegacyTextParserOption())
	if err != nil {
		t.Fatalf("NewFromPath(reopen again) error = %v", err)
	}
	t.Cleanup(func() { _ = reopenedAgain.Close() })
	latestAgain, err := reopenedAgain.GetLatestSnapshot(ctx)
	if err != nil {
		t.Fatalf("GetLatestSnapshot() after second reopen error = %v", err)
	}
	if latestAgain == nil || latestAgain.Config == nil || latestAgain.Config.System == nil {
		t.Fatalf("latest snapshot after second reopen = %#v, want config", latestAgain)
	}
	if latestAgain.Version != 3 {
		t.Fatalf("latest snapshot version after second reopen = %d, want 3", latestAgain.Version)
	}
	if latestAgain.Config.System.HostName != "router3" {
		t.Fatalf("latest hostname after second reopen = %q, want router3", latestAgain.Config.System.HostName)
	}
}

func TestSnapshotVersionSurvivesHistoryPruning(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "config.db")
	open := func() *Store {
		t.Helper()
		st, err := NewFromPath(path, testLegacyTextParserOption())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		return st
	}
	st := open()
	save := func(version uint64, host string) string {
		t.Helper()
		cfg := model.NewRouterConfig()
		cfg.System = &model.SystemConfig{HostName: host}
		id, err := st.SaveCommit(ctx, model.NewSnapshot(cfg, version, "alice", "test"))
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	verify := func(want uint64, host string) *model.ConfigSnapshot {
		t.Helper()
		snap, err := st.GetLatestSnapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if snap == nil || snap.Version != want || snap.Config.System.HostName != host {
			t.Fatalf("want version %d host %q, got %#v", want, host, snap)
		}
		return snap
	}
	save(1, "first")
	save(2, "second")
	target := save(3, "third")
	verify(3, "third")
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	// Simulate retention in a closed, disposable schema 2 DB. Keep only
	// current in both tables, so neither table's row count is a version.
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`DELETE FROM commit_history WHERE commit_id <> ?;
		DELETE FROM running_config WHERE is_current = 0`, target); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	st = open()
	count, err := st.ds.(commitHistoryCounter).CountCommitHistory(ctx)
	if err != nil || count != 1 {
		t.Fatalf("retained history = %d, err = %v", count, err)
	}
	third := verify(3, "third")
	save(third.Version+1, "fourth")
	verify(4, "fourth")
	prepared, err := st.PrepareRollback(ctx, model.NewSnapshot(third.Config, 5, "alice", "restore"), target)
	if err != nil {
		t.Fatal(err)
	}
	id, err := prepared.Commit(ctx)
	if err != nil || id == target {
		t.Fatalf("rollback ID = %q, err = %v", id, err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st = open()
	verify(5, "third")
}

func TestGetLatestSnapshotFallsBackToCommitHistoryCount(t *testing.T) {
	ds := &snapshotVersionCountingDatastore{
		running: &datastore.RunningConfig{
			ConfigText: "set system host-name router1\n",
		},
		count: 1234,
	}
	st := New(ds, testLegacyTextParserOption())

	latest, err := st.GetLatestSnapshot(context.Background())
	if err != nil {
		t.Fatalf("GetLatestSnapshot() error = %v", err)
	}
	if latest.Version != 1234 {
		t.Fatalf("latest version = %d, want 1234", latest.Version)
	}
	if ds.countCalls != 1 {
		t.Fatalf("CountCommitHistory calls = %d, want 1", ds.countCalls)
	}
	if ds.listCalls != 0 {
		t.Fatalf("ListCommitHistory calls = %d, want 0", ds.listCalls)
	}
}

func TestStoreRequiresInstanceLegacyTextParser(t *testing.T) {
	st, err := NewFromPath(filepath.Join(t.TempDir(), "config.db"))
	if err != nil {
		t.Fatalf("NewFromPath() error = %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	snap := model.NewSnapshot(&model.RouterConfig{
		System:     &model.SystemConfig{HostName: "router1"},
		Interfaces: map[string]*model.InterfaceConfig{},
	}, 1, "alice", "test")
	if _, err := st.SaveCommit(context.Background(), snap); err != nil {
		t.Fatalf("SaveCommit() error = %v", err)
	}

	_, err = st.GetLatestSnapshot(context.Background())
	if err == nil {
		t.Fatal("GetLatestSnapshot() error = nil, want missing parser error")
	}
	if !strings.Contains(err.Error(), "legacy text parser not initialized") {
		t.Fatalf("GetLatestSnapshot() error = %v, want missing parser error", err)
	}
}

func TestStoreUsesInstanceLegacyTextParser(t *testing.T) {
	ctx := context.Background()
	newStore := func(hostName string) *Store {
		t.Helper()
		st, err := NewFromPath(filepath.Join(t.TempDir(), "config.db"), WithLegacyTextParser(
			func(text string) (*model.RouterConfig, error) {
				if text == "" {
					t.Fatal("legacy parser received empty config text")
				}
				return &model.RouterConfig{
					System:     &model.SystemConfig{HostName: hostName},
					Interfaces: map[string]*model.InterfaceConfig{},
				}, nil
			},
		))
		if err != nil {
			t.Fatalf("NewFromPath() error = %v", err)
		}
		t.Cleanup(func() { _ = st.Close() })
		snap := model.NewSnapshot(&model.RouterConfig{
			System:     &model.SystemConfig{HostName: "stored"},
			Interfaces: map[string]*model.InterfaceConfig{},
		}, 1, "alice", "test")
		if _, err := st.SaveCommit(ctx, snap); err != nil {
			t.Fatalf("SaveCommit() error = %v", err)
		}
		return st
	}

	first := newStore("parser-one")
	second := newStore("parser-two")

	firstLatest, err := first.GetLatestSnapshot(ctx)
	if err != nil {
		t.Fatalf("first GetLatestSnapshot() error = %v", err)
	}
	secondLatest, err := second.GetLatestSnapshot(ctx)
	if err != nil {
		t.Fatalf("second GetLatestSnapshot() error = %v", err)
	}
	if firstLatest.Config.System.HostName != "parser-one" {
		t.Fatalf("first hostname = %q, want parser-one", firstLatest.Config.System.HostName)
	}
	if secondLatest.Config.System.HostName != "parser-two" {
		t.Fatalf("second hostname = %q, want parser-two", secondLatest.Config.System.HostName)
	}
}

func TestParseStoredConfigRejectsUnknownJSONFields(t *testing.T) {
	st := New(nil, testLegacyTextParserOption())

	_, err := st.parseStoredConfig(`{"system":{"host-name":"router1"},"unexpected":true}`)
	if err == nil {
		t.Fatal("parseStoredConfig() error = nil, want unknown field rejection")
	}
	if !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("parseStoredConfig() error = %v, want unknown field", err)
	}
}

func TestParseStoredConfigValidatesJSONModel(t *testing.T) {
	st := New(nil, testLegacyTextParserOption())

	_, err := st.parseStoredConfig(`{"interfaces":{"bad0":{"units":{}}}}`)
	if err == nil {
		t.Fatal("parseStoredConfig() error = nil, want model validation error")
	}
	if !strings.Contains(err.Error(), "validate stored JSON config") {
		t.Fatalf("parseStoredConfig() error = %v, want model validation context", err)
	}
}

func TestParseStoredConfigFallsBackToLegacySetCommands(t *testing.T) {
	st := New(nil, testLegacyTextParserOption())

	cfg, err := st.parseStoredConfig("set system host-name router1\n")
	if err != nil {
		t.Fatalf("parseStoredConfig() error = %v", err)
	}
	if cfg.System == nil || cfg.System.HostName != "router1" {
		t.Fatalf("parseStoredConfig() hostname = %#v, want router1", cfg.System)
	}
}

func isDatastoreNotFound(err error) bool {
	var dsErr *datastore.Error
	return errors.As(err, &dsErr) && dsErr.Code == datastore.ErrCodeNotFound
}

func TestSaveCommitPreservesOSPFPriorityZero(t *testing.T) {
	st, err := NewFromPath(filepath.Join(t.TempDir(), "config.db"), testLegacyTextParserOption())
	if err != nil {
		t.Fatalf("NewFromPath() error = %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	priority := 0
	snap := model.NewSnapshot(&model.RouterConfig{
		Interfaces: map[string]*model.InterfaceConfig{},
		Protocols: &model.ProtocolsConfig{
			OSPF: &model.OSPFConfig{
				Areas: map[string]*model.OSPFArea{
					"0.0.0.0": {
						Interfaces: map[string]*model.OSPFInterface{
							"ge-0/0/0": {Priority: &priority},
						},
					},
				},
			},
		},
	}, 1, "alice", "test")
	if _, err := st.SaveCommit(context.Background(), snap); err != nil {
		t.Fatalf("SaveCommit() error = %v", err)
	}

	running, err := st.Legacy().GetRunning(context.Background())
	if err != nil {
		t.Fatalf("GetRunning() error = %v", err)
	}
	want := "set protocols ospf area 0.0.0.0 interface ge-0/0/0 priority 0"
	if !strings.Contains(running.ConfigText, want) {
		t.Fatalf("running config = %q, want %q", running.ConfigText, want)
	}

	latest, err := st.GetLatestSnapshot(context.Background())
	if err != nil {
		t.Fatalf("GetLatestSnapshot() error = %v", err)
	}
	got := latest.Config.Protocols.OSPF.Areas["0.0.0.0"].Interfaces["ge-0/0/0"].Priority
	if got == nil || *got != 0 {
		t.Fatalf("latest OSPF priority = %v, want explicit 0", got)
	}
}

type reservationStore struct {
	datastore.Datastore
	active int
}

func (s *reservationStore) ReserveRollback(context.Context, string) (func(), error) {
	s.active++
	return func() { s.active-- }, nil
}

func TestRollbackReservationLifetime(t *testing.T) {
	ctx := t.Context()
	st, err := NewFromPath(filepath.Join(t.TempDir(), "config.db"), testLegacyTextParserOption())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ds := &reservationStore{Datastore: st.ds}
	st.ds = ds
	snap := model.NewSnapshot(model.NewRouterConfig(), 1, "alice", "test")
	id, err := st.SaveCommit(ctx, snap)
	if err != nil {
		t.Fatal(err)
	}
	for _, abort := range []bool{true, false} {
		p, err := st.PrepareRollback(ctx, snap, id)
		if err != nil || ds.active != 1 {
			t.Fatalf("prepare: active=%d err=%v", ds.active, err)
		}
		if _, err := st.PrepareRollback(ctx, snap, id); err == nil || ds.active != 1 {
			t.Fatal("conflicting prepare leaked a reservation")
		}
		if abort {
			err = p.Abort(ctx)
		} else {
			_, err = p.Commit(ctx)
		}
		if err != nil || ds.active != 0 {
			t.Fatalf("finish: active=%d err=%v", ds.active, err)
		}
	}
}

func TestPrepareRollbackConflictsWithExistingDatastoreLock(t *testing.T) {
	st, err := NewFromPath(filepath.Join(t.TempDir(), "config.db"), testLegacyTextParserOption())
	if err != nil {
		t.Fatalf("NewFromPath() error = %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	first := model.NewSnapshot(&model.RouterConfig{
		System:     &model.SystemConfig{HostName: "router1"},
		Interfaces: map[string]*model.InterfaceConfig{},
	}, 1, "alice", "first")
	firstID, err := st.SaveCommit(context.Background(), first)
	if err != nil {
		t.Fatalf("SaveCommit(first) error = %v", err)
	}

	second := model.NewSnapshot(&model.RouterConfig{
		System:     &model.SystemConfig{HostName: "router2"},
		Interfaces: map[string]*model.InterfaceConfig{},
	}, 2, "alice", "second")
	if _, err := st.SaveCommit(context.Background(), second); err != nil {
		t.Fatalf("SaveCommit(second) error = %v", err)
	}

	if err := st.Legacy().AcquireLock(context.Background(), &datastore.LockRequest{
		Target:    datastore.LockTargetCandidate,
		SessionID: "netconf-session",
		User:      "bob",
	}); err != nil {
		t.Fatalf("AcquireLock() error = %v", err)
	}

	_, err = st.PrepareRollback(context.Background(), first, firstID)
	if err == nil {
		t.Fatal("PrepareRollback() expected lock conflict")
	}
}

func TestPrepareRollbackPersistsRollbackHistory(t *testing.T) {
	st, err := NewFromPath(filepath.Join(t.TempDir(), "config.db"), testLegacyTextParserOption())
	if err != nil {
		t.Fatalf("NewFromPath() error = %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	first := model.NewSnapshot(&model.RouterConfig{
		System:     &model.SystemConfig{HostName: "router1"},
		Interfaces: map[string]*model.InterfaceConfig{},
	}, 1, "alice", "first")
	firstID, err := st.SaveCommit(context.Background(), first)
	if err != nil {
		t.Fatalf("SaveCommit(first) error = %v", err)
	}

	second := model.NewSnapshot(&model.RouterConfig{
		System:     &model.SystemConfig{HostName: "router2"},
		Interfaces: map[string]*model.InterfaceConfig{},
	}, 2, "alice", "second")
	if _, err := st.SaveCommit(context.Background(), second); err != nil {
		t.Fatalf("SaveCommit(second) error = %v", err)
	}

	prepared, err := st.PrepareRollback(context.Background(), first, firstID)
	if err != nil {
		t.Fatalf("PrepareRollback() error = %v", err)
	}
	rollbackID, err := prepared.Commit(context.Background())
	if err != nil {
		t.Fatalf("prepared rollback Commit() error = %v", err)
	}

	running, err := st.Legacy().GetRunning(context.Background())
	if err != nil {
		t.Fatalf("GetRunning() error = %v", err)
	}
	if !strings.Contains(running.ConfigText, "set system host-name router1") {
		t.Fatalf("running config = %q, want rolled back router1", running.ConfigText)
	}

	rollback, err := st.Legacy().GetCommit(context.Background(), rollbackID)
	if err != nil {
		t.Fatalf("GetCommit(rollback) error = %v", err)
	}
	if !rollback.IsRollback {
		t.Fatalf("rollback commit IsRollback = false, want true")
	}

	lockInfo, err := st.Legacy().GetLockInfo(context.Background(), datastore.LockTargetCandidate)
	if err != nil {
		t.Fatalf("GetLockInfo() error = %v", err)
	}
	if lockInfo.IsLocked {
		t.Fatalf("candidate lock is still held by %q", lockInfo.SessionID)
	}
}

func testLegacyTextParserOption() Option {
	return WithLegacyTextParser(func(text string) (*model.RouterConfig, error) {
		cfg, err := pkgconfig.NewParser(strings.NewReader(text)).Parse()
		if err != nil {
			return nil, err
		}
		return model.FromLegacyConfig(cfg), nil
	})
}

type snapshotVersionCountingDatastore struct {
	datastore.Datastore
	running    *datastore.RunningConfig
	count      uint64
	countCalls int
	listCalls  int
}

func (ds *snapshotVersionCountingDatastore) GetRunning(ctx context.Context) (*datastore.RunningConfig, error) {
	return ds.running, nil
}

func (ds *snapshotVersionCountingDatastore) CountCommitHistory(ctx context.Context) (uint64, error) {
	ds.countCalls++
	return ds.count, nil
}

func (ds *snapshotVersionCountingDatastore) ListCommitHistory(ctx context.Context, opts *datastore.HistoryOptions) ([]*datastore.CommitHistoryEntry, error) {
	ds.listCalls++
	return nil, errors.New("ListCommitHistory should not be called when CountCommitHistory is available")
}
