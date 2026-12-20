package datastore

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/akam1o/arca-router/internal/sqlitetest"
)

func newV3TestStore(t *testing.T) *sqliteDatastore {
	t.Helper()
	return openV3TestStore(t, filepath.Join(t.TempDir(), "config.db"), sqliteCreateV3)
}

func reopenV3TestStore(t *testing.T, ds *sqliteDatastore) *sqliteDatastore {
	t.Helper()
	if err := ds.Close(); err != nil {
		t.Fatal(err)
	}
	return openV3TestStore(t, ds.dbPath, sqliteReopenV3)
}

func openV3TestStore(t *testing.T, path string, mode sqliteMode) *sqliteDatastore {
	t.Helper()
	ds, err := openSQLite(&Config{Backend: BackendSQLite, SQLitePath: path}, mode)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ds.Close() })
	return ds.(*sqliteDatastore)
}

func TestSQLiteV3Isolation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.db")
	cfg := &Config{Backend: BackendSQLite, SQLitePath: path}
	stable := openSQLiteDatastoreForTest(t, path)
	if err := stable.Close(); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []sqliteMode{sqliteCreateV3, sqliteReopenV3} {
		if ds, err := openSQLite(cfg, mode); err == nil {
			_ = ds.Close()
			t.Fatal("accepted existing schema 2 database")
		}
	}
	stable = openSQLiteDatastoreForTest(t, path)
	if v, err := NewSQLiteMigrationManager(stable.db, path).GetCurrentVersion(); err != nil || v != 2 {
		t.Fatalf("stable schema changed: %d, %v", v, err)
	}
	dir := t.TempDir()
	cfg.SQLitePath = filepath.Join(dir, "v3.db")
	wal := cfg.SQLitePath + "-wal"
	if err := os.WriteFile(wal, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if ds, err := openSQLite(cfg, sqliteCreateV3); err == nil {
		_ = ds.Close()
		t.Fatal("created database over existing WAL")
	}
	if data, err := os.ReadFile(wal); err != nil || string(data) != "keep" {
		t.Fatal("modified existing WAL")
	}
	ds := newV3TestStore(t)
	if err := ds.Close(); err != nil {
		t.Fatal(err)
	}
	cfg.SQLitePath = ds.dbPath
	if old, err := openSQLite(cfg, sqliteStable); err == nil {
		_ = old.Close()
		t.Fatal("legacy opener accepted schema 3")
	}
}

func TestSQLiteV3Connections(t *testing.T) {
	ds := newV3TestStore(t)
	ctx := t.Context()
	for range 4 {
		conn, err := ds.db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		for key, want := range map[string]string{
			"foreign_keys": "1", "journal_mode": "wal", "synchronous": "2", "busy_timeout": "5000", "auto_vacuum": "2", "cache_size": "-64000",
		} {
			var got string
			if err := conn.QueryRowContext(ctx, "PRAGMA "+key).Scan(&got); err != nil || got != want {
				t.Fatalf("%s=%q want %q: %v", key, got, want, err)
			}
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO running_config VALUES(1,'missing')`); err == nil {
			t.Fatal("accepted dangling running pointer")
		}
	}
}

func TestSQLiteV3InconsistentPending(t *testing.T) {
	ds := newV3TestStore(t)
	ctx := t.Context()
	mustExec(t, ds.db, `INSERT INTO commit_history(commit_id,user,config_text)
		VALUES ('first','alice','a'),('second','alice','b'),('third','alice','c');
		INSERT INTO running_config VALUES(1,'third');
		INSERT INTO pending_confirmation VALUES(1,'second','first',1)`)
	if _, err := ds.PendingConfirmation(ctx); err == nil {
		t.Fatal("accepted pending commit different from running")
	}
	if err := ds.AcquireLock(ctx, &LockRequest{Target: LockTargetCandidate, SessionID: "test", User: "alice"}); err == nil {
		t.Fatal("allowed candidate writer with inconsistent confirmation")
	}
	if err := ds.Expire(ctx, PendingCommit{CommitID: "second", PreviousID: "first"}); err == nil {
		t.Fatal("overwrote newer running revision")
	}
	if r, v, err := ds.GetRunningWithVersion(ctx); err != nil || v != 3 || r.CommitID != "third" {
		t.Fatalf("unexpected running version=%d err=%v", v, err)
	}
}

func TestSQLiteV3Revisions(t *testing.T) {
	ctx := t.Context()
	ds := newV3TestStore(t)
	var dsErr *Error
	if _, err := ds.GetRunning(ctx); !errors.As(err, &dsErr) || dsErr.Code != ErrCodeNotFound {
		t.Fatalf("empty store: %v", err)
	}
	lock := &LockRequest{Target: LockTargetCandidate, User: "alice", SessionID: "test"}
	req := &CommitRequest{User: lock.User, SessionID: lock.SessionID}
	prepare := func(text string) {
		t.Helper()
		if err := ds.AcquireLock(ctx, lock); err != nil {
			t.Fatal(err)
		}
		if err := ds.SaveCandidate(ctx, lock.SessionID, text); err != nil {
			t.Fatal(err)
		}
	}
	first := "set system host-name first\n"
	prepare(first)
	base, err := ds.Commit(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ds.db.Exec(`DELETE FROM commit_history`); err == nil {
		t.Fatal("deleted running history")
	}
	if _, err := ds.db.Exec(`INSERT INTO running_config VALUES(2,?)`, base); err == nil {
		t.Fatal("accepted second running pointer")
	}
	prepare("set system host-name second\n")
	mustExec(t, ds.db, `CREATE TRIGGER fail_audit BEFORE INSERT ON audit_log
		BEGIN SELECT RAISE(ABORT,'forced audit failure'); END`)
	req.ConfirmMinutes = 1
	if _, err := ds.Commit(ctx, req); err == nil || !strings.Contains(err.Error(), "audit") {
		t.Fatalf("expected audit failure: %v", err)
	}
	if p, err := ds.PendingConfirmation(ctx); err != nil || p != nil {
		t.Fatalf("pending state after failed commit: %v", err)
	}
	if n, err := ds.CountCommitHistory(ctx); err != nil || n != 1 {
		t.Fatalf("history after failed commit: %d %v", n, err)
	}
	if r, v, err := ds.GetRunningWithVersion(ctx); err != nil || v != 1 || r.CommitID != base {
		t.Fatalf("running changed after failure: %v", err)
	}
	mustExec(t, ds.db, "DROP TRIGGER fail_audit")
	req.ConfirmMinutes = 0
	second, err := ds.Commit(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, ds.db, `UPDATE commit_history SET timestamp='2001-01-01 00:00:00' WHERE commit_id=?`, second)
	history, err := ds.ListCommitHistory(ctx, &HistoryOptions{Limit: 2})
	if err != nil || len(history) != 2 || history[0].CommitID != second || history[1].CommitID != base {
		t.Fatalf("wrong sequence order: %v", err)
	}
	if err := ds.AcquireLock(ctx, lock); err != nil {
		t.Fatal(err)
	}
	id, err := ds.Rollback(ctx, &RollbackRequest{User: lock.User, SessionID: lock.SessionID, CommitID: base})
	if err != nil || id == base || id == second {
		t.Fatalf("rollback: %v", err)
	}
	mustExec(t, ds.db, `DELETE FROM commit_history WHERE seq < 3`)
	ds = reopenV3TestStore(t, ds)
	if r, v, err := ds.GetRunningWithVersion(ctx); err != nil || v != 3 || r.CommitID != id || r.ConfigText != first {
		t.Fatalf("rollback after reopen: version=%d err=%v", v, err)
	}
	mustExec(t, ds.db, "DELETE FROM running_config")
	if _, err := ds.GetRunning(ctx); !errors.As(err, &dsErr) || dsErr.Code != ErrCodeInternal {
		t.Fatalf("missing running pointer treated as empty: %v", err)
	}
	if err := ds.Close(); err != nil {
		t.Fatal(err)
	}
	if invalid, err := openSQLite(&Config{Backend: BackendSQLite, SQLitePath: ds.dbPath}, sqliteReopenV3); err == nil {
		_ = invalid.Close()
		t.Fatal("reopened inconsistent database")
	}
}

func TestSQLiteV3StorageComparison(t *testing.T) {
	if os.Getenv("ARCA_SQLITE_BASELINE") != "1" {
		t.Skip("writes several GiB to temporary databases")
	}
	const size, commits = 1 << 20, 1000
	text, _ := sqlitetest.StaticConfig(size)
	for _, version := range []int{2, 3} {
		t.Run(fmt.Sprintf("schema%d", version), func(t *testing.T) {
			ctx := t.Context()
			var ds *sqliteDatastore
			if version == 2 {
				ds = openSQLiteDatastoreForTest(t, filepath.Join(t.TempDir(), "config.db"))
			} else {
				ds = newV3TestStore(t)
			}
			lock := &LockRequest{Target: LockTargetCandidate, User: "lab", SessionID: "baseline"}
			latency := make([]time.Duration, commits)
			for i := 1; i <= commits; i++ {
				if err := ds.AcquireLock(ctx, lock); err != nil {
					t.Fatal(err)
				}
				if err := ds.SaveCandidate(ctx, lock.SessionID, text(i)); err != nil {
					t.Fatal(err)
				}
				start := time.Now()
				if _, err := ds.Commit(ctx, &CommitRequest{User: lock.User, SessionID: lock.SessionID}); err != nil {
					t.Fatal(err)
				}
				latency[i-1] = time.Since(start)
			}
			slices.Sort(latency)
			t.Logf("schema=%d commit_p50=%s commit_p99=%s", version, latency[commits/2-1], latency[commits*99/100-1])
			if n, err := ds.CountCommitHistory(ctx); err != nil || n != commits {
				t.Fatalf("history count: %d %v", n, err)
			}
			if ds.v3 {
				var total, pointers int
				if err := ds.db.QueryRow(`SELECT sum(config_size_bytes), (SELECT count(*) FROM running_config)
					FROM commit_history`).Scan(&total, &pointers); err != nil || total != size*commits || pointers != 1 {
					t.Fatalf("stored bytes=%d pointers=%d: %v", total, pointers, err)
				}
			}
			if err := ds.Close(); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(ds.dbPath)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("schema=%d commits=%d closed_db_bytes=%d", version, commits, info.Size())
			if ds.v3 {
				ds = openV3TestStore(t, ds.dbPath, sqliteReopenV3)
			} else {
				ds = openSQLiteDatastoreForTest(t, ds.dbPath)
			}
			if r, v, err := ds.GetRunningWithVersion(ctx); err != nil || v != commits || r.ConfigText != text(commits) {
				t.Fatalf("restored version=%d: %v", v, err)
			}
		})
	}
}
