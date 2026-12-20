package datastore

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/akam1o/arca-router/internal/commitpolicy"
	"github.com/akam1o/arca-router/internal/sqlitetest"
	"github.com/akam1o/arca-router/pkg/config"
)

const retentionCommand = "set system configuration-database max-configurations "

func TestCommittedPolicy(t *testing.T) {
	ds := newV3TestStore(t)
	ctx := t.Context()
	text := retentionCommand + "1"
	cfg, err := config.NewParser(strings.NewReader(text)).Parse()
	if err != nil {
		t.Fatal(err)
	}
	bound := commitpolicy.New(text, cfg).Bind(ctx)
	cfg.System.ConfigurationDatabase.MaxConfigurations = 0
	req := &CommitRequest{User: "lab", SessionID: "candidate"}
	save := func(s string) {
		t.Helper()
		if err := ds.AcquireLock(ctx, &LockRequest{User: req.User, SessionID: req.SessionID, Target: LockTargetCandidate}); err != nil {
			t.Fatal(err)
		}
		if err := ds.SaveCandidate(ctx, req.SessionID, s); err != nil {
			t.Fatal(err)
		}
	}
	save(text)
	mustExec(t, ds.db, `CREATE TRIGGER reject BEFORE INSERT ON audit_log BEGIN SELECT RAISE(ABORT,'reject'); END`)
	if _, err := ds.Commit(bound, req); err == nil || ds.historyGC.policy.Load() != nil {
		t.Fatal("failed commit published policy")
	}
	mustExec(t, ds.db, "DROP TRIGGER reject")
	id, err := ds.Commit(bound, req)
	p := ds.historyGC.policy.Load()
	if err != nil || p == nil || p.id != id || p.limit != 1 {
		t.Fatalf("committed policy: %+v %v", p, err)
	}
	save(retentionCommand + "0")
	if _, err := ds.Commit(bound, req); err != nil {
		t.Fatal(err)
	}
	if ds.historyGC.policy.Load() != p {
		t.Fatal("replaced candidate reused an unrelated limit")
	}
	if n, err := ds.pruneHistoryBatch(ctx, ds.db, &historyPolicy{}); err != nil || n != 0 || ds.historyGC.policy.Load().limit != 0 {
		t.Fatalf("replacement: deleted=%d err=%v", n, err)
	}
}

func TestRetentionBodyCache(t *testing.T) {
	g := newHistoryGC(nil)
	text, _ := sqlitetest.StaticConfig(128 << 10)
	_, body, _ := strings.Cut(text(1), "\n")
	if n, err := g.resolveLimit(text(1)); err != nil || n != 100 || g.bodyDigest.Load() == nil {
		t.Fatalf("initial: %d %v", n, err)
	}
	first := g.bodyDigest.Load()
	for _, header := range []string{"", retentionCommand + "0\n", retentionCommand + "10000\n", "set system host-name changed\n" + retentionCommand + "1\n", retentionCommand + "-1\n"} {
		got, err := g.resolveLimit(header + body)
		want, parseErr := runningLimit(header + body)
		if (err == nil) != (parseErr == nil) || got != want || first != g.bodyDigest.Load() {
			t.Fatalf("header %q: got=%d %v want=%d %v", header, got, err, want, parseErr)
		}
	}
	for _, input := range []string{
		body + "\n" + retentionCommand + "0",
		body + "\nset\tsystem\tconfiguration-database max-configurations 1",
		body + "\nnot-a-command",
		"set system host-name \"line\n" + retentionCommand + "1\"\n" + body,
		retentionCommand + "1 # comment\n" + body,
		`{"system":{"configuration-database":{"max-configurations":0}}}` + strings.Repeat(" ", 65536),
	} {
		got, err := g.resolveLimit(input)
		want, parseErr := runningLimit(input)
		if (err == nil) != (parseErr == nil) || got != want {
			t.Fatalf("fallback: got=%d %v want=%d %v", got, err, want, parseErr)
		}
	}
}

func retentionCommit(t *testing.T, ds *sqliteDatastore, text string, minutes uint32) string {
	t.Helper()
	ctx := t.Context()
	lock := &LockRequest{User: "alice", SessionID: "test", Target: LockTargetCandidate}
	if err := ds.AcquireLock(ctx, lock); err != nil {
		t.Fatal(err)
	}
	if err := ds.SaveCandidate(ctx, lock.SessionID, text); err != nil {
		t.Fatal(err)
	}
	id, err := ds.Commit(ctx, &CommitRequest{User: lock.User, SessionID: lock.SessionID, ConfirmMinutes: minutes})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func waitForHistory(t *testing.T, ds *sqliteDatastore, want uint64, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		n, err := ds.CountCommitHistory(t.Context())
		if err != nil || n < want || time.Now().After(deadline) {
			t.Fatalf("history count %d, want %d: %v", n, want, err)
		}
		if n == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestHistoryLimits(t *testing.T) {
	stable := openSQLiteDatastoreForTest(t, filepath.Join(t.TempDir(), "stable.db"))
	stable.StartHistoryGC()
	if stable.historyGC != nil {
		t.Fatal("schema 2 must never prune")
	}
	for text, want := range map[string]int{
		"set system host-name router": 100,
		retentionCommand + "0":        0,
		retentionCommand + "10000":    10000,
		`{"system":{"configuration-database":{"max-configurations":1}}}`: 1,
	} {
		if n, err := runningLimit(text); err != nil || n != want {
			t.Fatalf("limit=%d want %d err=%v", n, want, err)
		}
	}
	for _, override := range []int{0, 1, 2} {
		t.Run(fmt.Sprint(override), func(t *testing.T) {
			cfg := &Config{Backend: BackendSQLite, SQLitePath: filepath.Join(t.TempDir(), "config.db"), SQLiteMaxConfigurations: &override}
			raw, err := openSQLite(cfg, sqliteCreateV3)
			if err != nil {
				t.Fatal(err)
			}
			ds := raw.(*sqliteDatastore)
			t.Cleanup(func() { _ = ds.Close() })
			for range 3 {
				retentionCommit(t, ds, retentionCommand+"1", 0)
			}
			n, err := ds.pruneHistoryBatch(t.Context(), ds.db, &historyPolicy{})
			if err != nil || n != []int{0, 2, 1}[override] {
				t.Fatalf("override %d deleted %d: %v", override, n, err)
			}
		})
	}
}

func TestHistoryBatchBoundaries(t *testing.T) {
	ds := newV3TestStore(t)
	mustExec(t, ds.db, `WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<14)
		INSERT INTO commit_history(commit_id,user,config_text) SELECT 'r'||x,'alice','a' FROM n;
		UPDATE commit_history SET config_text=CAST(zeroblob(16777217) AS TEXT) WHERE seq=1;
		UPDATE commit_history SET config_text=CAST(zeroblob(8388608) AS TEXT) WHERE seq IN (2,3)`)
	current := retentionCommit(t, ds, retentionCommand+"1", 0)
	var policy historyPolicy
	for _, want := range []int{1, 2, 10, 1, 0} {
		n, err := ds.pruneHistoryBatch(t.Context(), ds.db, &policy)
		if err != nil || n != want {
			t.Fatalf("deleted %d want %d: %v", n, want, err)
		}
	}
	if r, v, err := ds.GetRunningWithVersion(t.Context()); err != nil || v != 15 || r.CommitID != current {
		t.Fatalf("lost current: %d %v", v, err)
	}
}

func TestHistoryRechecksRunningPolicy(t *testing.T) {
	ds := newV3TestStore(t)
	var policy historyPolicy
	for range 12 {
		retentionCommit(t, ds, retentionCommand+"1", 0)
	}
	for _, want := range []int{10, 0} {
		n, err := ds.pruneHistoryBatch(t.Context(), ds.db, &policy)
		if err != nil || n != want {
			t.Fatalf("deleted %d want %d: %v", n, want, err)
		}
		if want == 10 {
			retentionCommit(t, ds, retentionCommand+"0", 0)
		}
	}
	retentionCommit(t, ds, retentionCommand+"10001", 0)
	if n, err := ds.pruneHistoryBatch(t.Context(), ds.db, &policy); err == nil || n != 0 {
		t.Fatal("invalid policy did not suspend pruning")
	}
}

func TestHistoryPendingAndRollback(t *testing.T) {
	ctx := t.Context()
	ds := newV3TestStore(t)
	first := retentionCommit(t, ds, retentionCommand+"0", 0)
	retentionCommit(t, ds, "set system host-name second", 0)
	trial := retentionCommit(t, ds, retentionCommand+"1", 1)
	var policy historyPolicy
	if n, err := ds.pruneHistoryBatch(ctx, ds.db, &policy); err != nil || n != 0 {
		t.Fatalf("pruned during confirmation: %d %v", n, err)
	}
	mustExec(t, ds.db, `UPDATE running_config SET commit_id=?`, first)
	if n, err := ds.pruneHistoryBatch(ctx, ds.db, &policy); err == nil || n != 0 {
		t.Fatal("invalid pending state did not block GC")
	}
	mustExec(t, ds.db, `UPDATE running_config SET commit_id=?`, trial)
	mustExec(t, ds.db, `UPDATE pending_confirmation SET previous_id=?`, first)
	if n, err := ds.pruneHistoryBatch(ctx, ds.db, &policy); err == nil || n != 0 {
		t.Fatal("invalid previous revision did not block GC")
	}
	mustExec(t, ds.db, `UPDATE pending_confirmation SET previous_id=(SELECT commit_id FROM commit_history WHERE seq=2)`)
	if err := ds.Confirm(ctx, trial, "alice"); err != nil {
		t.Fatal(err)
	}
	release, err := ds.ReserveRollback(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := ds.pruneHistoryBatch(ctx, ds.db, &policy); err != nil || n != 0 {
		t.Fatalf("pruned during rollback: %d %v", n, err)
	}
	if err := ds.AcquireLock(ctx, &LockRequest{SessionID: "test", User: "alice", Target: LockTargetCandidate}); err != nil {
		t.Fatal(err)
	}
	if _, err := ds.Rollback(ctx, &RollbackRequest{SessionID: "test", User: "alice", CommitID: first}); err != nil {
		t.Fatal(err)
	}
	release()
	release()
	if n, err := ds.pruneHistoryBatch(ctx, ds.db, &policy); err != nil || n != 0 || policy.limit != 0 {
		t.Fatalf("rollback did not restore unlimited policy: %d %v", n, err)
	}
	trial = retentionCommit(t, ds, retentionCommand+"1", 1)
	ds.StartHistoryGC()
	if err := ds.Confirm(ctx, trial, "alice"); err != nil {
		t.Fatal(err)
	}
	waitForHistory(t, ds, 1, 5*time.Second)
	if _, err := ds.ReserveRollback(ctx, first); err == nil {
		t.Fatal("reserved deleted revision")
	}
}

func TestHistoryWorkerRecovery(t *testing.T) {
	ds := newV3TestStore(t)
	retentionCommit(t, ds, "set system host-name old", 0)
	mustExec(t, ds.db, `CREATE TRIGGER fail_gc BEFORE DELETE ON commit_history BEGIN SELECT RAISE(ABORT,'forced failure'); END`)
	last := retentionCommit(t, ds, retentionCommand+"1", 0)
	if len(ds.historyGC.wake) != 1 {
		t.Fatal("expected coalesced wakeup")
	}
	if _, err := ds.pruneHistoryBatch(t.Context(), ds.db, &historyPolicy{}); err == nil {
		t.Fatal("expected delete failure")
	}
	if r, err := ds.GetRunning(t.Context()); err != nil || r.CommitID != last {
		t.Fatal("GC failure changed committed configuration")
	}
	mustExec(t, ds.db, "DROP TRIGGER fail_gc")
	ds = reopenV3TestStore(t, ds)
	ds.StartHistoryGC()
	ds.StartHistoryGC()
	waitForHistory(t, ds, 1, 5*time.Second)
	if err := ds.Close(); err != nil {
		t.Fatal(err)
	}
	ds.StartHistoryGC()
	select {
	case <-ds.historyGC.done:
	default:
		t.Fatal("worker survived close")
	}
}

func TestHistoryWorkerScale(t *testing.T) {
	if os.Getenv("ARCA_SQLITE_GC_SCALE") != "1" {
		t.Skip("writes 10000 revisions")
	}
	ds := newV3TestStore(t)
	ds.StartHistoryGC()
	text, _ := sqlitetest.StaticConfig(4096)
	const count = 10000
	elapsed := make([]time.Duration, count)
	var last string
	for i := range count {
		start := time.Now()
		last = retentionCommit(t, ds, text(i+1), 0)
		elapsed[i] = time.Since(start)
	}
	start := time.Now()
	waitForHistory(t, ds, 100, 4*time.Minute)
	drain := time.Since(start)
	busy := ds.historyGC.busy.Load()
	ds = reopenV3TestStore(t, ds)
	r, v, err := ds.GetRunningWithVersion(t.Context())
	if err != nil || v != count || r.CommitID != last || r.ConfigText != text(count) {
		t.Fatalf("lost current after pruning: %d %v", v, err)
	}
	h, err := ds.ListCommitHistory(t.Context(), &HistoryOptions{Limit: 101})
	if err != nil || len(h) != 100 || h[99].ConfigText != text(count-99) {
		t.Fatalf("unexpected retention: %d %v", len(h), err)
	}
	slices.Sort(elapsed)
	t.Logf("commits=%d retained=%d version=%d lock_save_commit_p99=%v drain=%v busy=%d", count, len(h), v, elapsed[count*99/100-1], drain, busy)
}
