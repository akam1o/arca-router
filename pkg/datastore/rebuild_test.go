package datastore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/akam1o/arca-router/internal/sqlitetest"
)

func TestRebuildStorage(t *testing.T) {
	if os.Getenv("ARCA_SQLITE_BASELINE") != "1" {
		t.Skip("requires space for the source, backup and new database")
	}
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "config.db")
	ds := openSQLiteDatastoreForTest(t, path)
	text, _ := sqlitetest.StaticConfig(1 << 20)
	const count = 100
	ids := make([]string, count)
	for i := range ids {
		if err := ds.AcquireLock(ctx, &LockRequest{SessionID: "lab", User: "alice", Target: LockTargetCandidate}); err != nil {
			t.Fatal(err)
		}
		if err := ds.SaveCandidate(ctx, "lab", text(i+1)); err != nil {
			t.Fatal(err)
		}
		id, err := ds.Commit(ctx, &CommitRequest{SessionID: "lab", User: "alice"})
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = id
	}
	if err := ds.Close(); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	r, err := rebuildSQLiteV3(ctx, path, nil)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	backup, err := os.Stat(r.Backup)
	if err != nil {
		t.Fatal(err)
	}
	current, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	ds = openV3TestStore(t, path, sqliteReopenV3)
	for i, id := range ids {
		h, err := ds.GetCommit(ctx, id)
		if err != nil || h.ConfigText != text(i+1) {
			t.Fatalf("revision %d: %v", i+1, err)
		}
	}
	t.Logf("revisions=%d backup_bytes=%d v3_bytes=%d rebuild=%v", count, backup.Size(), current.Size(), elapsed)
}

func legacyFixture(t *testing.T, version int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.db")
	writeLegacyFixture(t, path, version)
	return path
}

func writeLegacyFixture(t *testing.T, path string, version int) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	db := openMigrationTestDB(t, path)
	for _, file := range []string{"migrations/001_init.sql", "migrations/002_target_based_locks.sql"}[:version] {
		body, err := migrationsFS.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, db, string(body))
	}
	mustExec(t, db, `INSERT INTO running_config(id,commit_id,config_text,timestamp,is_current)
		VALUES(4,'old','set system host-name old','2026-01-02 00:00:00',0),
		      (11,'current','set system host-name current','2026-01-01 00:00:00',1);
		INSERT INTO commit_history(commit_id,user,config_text,timestamp)
			SELECT commit_id,'alice',config_text,timestamp FROM running_config;
		INSERT INTO audit_log(id,user,action,result) VALUES(7,'alice','commit','success');
		INSERT INTO candidate_configs(session_id,config_text) VALUES('stale','temporary');`)
	closeDB(t, db)
}

func TestRebuildLegacy(t *testing.T) {
	for _, version := range []int{1, 2} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			ctx := t.Context()
			path := legacyFixture(t, version)
			r, err := rebuildSQLiteV3(ctx, path, nil)
			if err != nil || !r.Installed {
				t.Fatalf("rebuild: %+v %v", r, err)
			}
			if err := verifySnapshot(ctx, r.Backup, version); err != nil {
				t.Fatal(err)
			}
			for _, file := range []string{path, r.Backup} {
				if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0600 {
					t.Fatalf("permissions: %v %v", info, err)
				}
			}
			ds := openV3TestStore(t, path, sqliteReopenV3)
			h, err := ds.ListCommitHistory(ctx, &HistoryOptions{Limit: 2})
			if err != nil || len(h) != 2 || h[0].CommitID != "current" || h[1].CommitID != "old" {
				t.Fatalf("history: %v", err)
			}
			if run, v, err := ds.GetRunningWithVersion(ctx); err != nil || v != 11 || run.CommitID != "current" {
				t.Fatalf("running: %d %v", v, err)
			}
			if err := ds.AcquireLock(ctx, &LockRequest{SessionID: "test", User: "alice", Target: LockTargetCandidate}); err != nil {
				t.Fatal(err)
			}
			if _, err := ds.Rollback(ctx, &RollbackRequest{SessionID: "test", User: "alice", CommitID: "old"}); err != nil {
				t.Fatal(err)
			}
			if run, v, err := ds.GetRunningWithVersion(ctx); err != nil || v != 12 || run.ConfigText != "set system host-name old" {
				t.Fatalf("rollback: %d %v", v, err)
			}
		})
	}
}

func TestRebuildPending(t *testing.T) {
	ctx := t.Context()
	path := legacyFixture(t, 2)
	ds := openSQLiteDatastoreForTest(t, path)
	if err := ds.AcquireLock(ctx, &LockRequest{SessionID: "test", User: "alice", Target: LockTargetCandidate}); err != nil {
		t.Fatal(err)
	}
	if err := ds.SaveCandidate(ctx, "test", "set system host-name trial"); err != nil {
		t.Fatal(err)
	}
	if _, err := ds.Commit(ctx, &CommitRequest{SessionID: "test", User: "alice", ConfirmMinutes: 1}); err != nil {
		t.Fatal(err)
	}
	p, err := ds.PendingConfirmation(ctx)
	if err != nil || p == nil {
		t.Fatal(err)
	}
	if err := ds.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := rebuildSQLiteV3(ctx, path, nil); err != nil {
		t.Fatal(err)
	}
	ds = openV3TestStore(t, path, sqliteReopenV3)
	got, err := ds.PendingConfirmation(ctx)
	if err != nil || got == nil || *got != *p {
		t.Fatalf("pending changed: %v", err)
	}
	if n, err := ds.CountCommitHistory(ctx); err != nil || n != 3 {
		t.Fatalf("missing history: %d %v", n, err)
	}
	mustExec(t, ds.db, "UPDATE pending_confirmation SET deadline_ns=?", time.Now().Add(-time.Second).UnixNano())
	if err := ds.Expire(ctx, *got); err != nil {
		t.Fatal(err)
	}
	if run, v, err := ds.GetRunningWithVersion(ctx); err != nil || v != 13 || run.ConfigText != "set system host-name current" {
		t.Fatalf("expired: %d %v", v, err)
	}
}

func TestRebuildUnrecordedV2(t *testing.T) {
	path := legacyFixture(t, 2)
	db := openMigrationTestDB(t, path)
	mustExec(t, db, "DELETE FROM schema_version WHERE version=2")
	closeDB(t, db)
	r, err := rebuildSQLiteV3(t.Context(), path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifySnapshot(t.Context(), r.Backup, 1); err != nil {
		t.Fatal(err)
	}
}

func TestRebuildExclusiveAccess(t *testing.T) {
	path := legacyFixture(t, 2)
	lock, err := AcquireSQLiteProcessLock(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	if _, err := rebuildSQLiteV3(t.Context(), path, nil); err == nil {
		t.Fatal("ignored daemon lock")
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	db := openMigrationTestDB(t, path)
	defer func() { _ = db.Close() }()
	mustExec(t, db, `PRAGMA journal_mode=WAL; BEGIN IMMEDIATE`)
	if r, err := rebuildSQLiteV3(t.Context(), path, nil); err == nil || r.Backup != "" {
		t.Fatal("accepted active writer")
	}
	mustExec(t, db, "ROLLBACK")
	closeDB(t, db)
	r, err := rebuildSQLiteV3(t.Context(), path, func(stage string) error {
		if stage == "backup" {
			other, err := sql.Open("sqlite3", path+"?_busy_timeout=10")
			if err != nil {
				return err
			}
			defer func() { _ = other.Close() }()
			if _, err := other.Exec("BEGIN IMMEDIATE"); err == nil {
				return fmt.Errorf("writer entered during rebuild")
			}
		}
		if stage == "before-rename" {
			return os.WriteFile(path+"-wal", []byte("do not remove"), 0600)
		}
		return nil
	})
	if err == nil || r.Installed || r.Backup == "" {
		t.Fatalf("expected sidecar refusal: %+v %v", r, err)
	}
	if data, err := os.ReadFile(path + "-wal"); err != nil || string(data) != "do not remove" {
		t.Fatalf("unexpected WAL handling: %v", err)
	}
}

func TestRebuildRejectsInvalidSource(t *testing.T) {
	for name, stmt := range map[string]string{
		"unknown":  "DROP TABLE schema_version",
		"future":   "INSERT INTO schema_version(version) VALUES(99)",
		"custom":   "CREATE TABLE extra(value TEXT)",
		"missing":  "DELETE FROM commit_history WHERE commit_id='old'",
		"mismatch": "UPDATE running_config SET config_text='bad' WHERE id=4",
		"pending":  "INSERT INTO candidate_configs(session_id,config_text) VALUES('arca:pending-confirmation:v1','{}')",
	} {
		t.Run(name, func(t *testing.T) {
			path := legacyFixture(t, 2)
			db := openMigrationTestDB(t, path)
			mustExec(t, db, stmt)
			closeDB(t, db)
			if r, err := rebuildSQLiteV3(t.Context(), path, nil); err == nil || r.Installed || r.Backup != "" {
				t.Fatalf("invalid source accepted: %+v %v", r, err)
			}
		})
	}
}

func TestRebuildFailures(t *testing.T) {
	for _, stage := range []string{"backup", "upgrade", "copy", "verified", "before-rename", "renamed"} {
		t.Run(stage, func(t *testing.T) {
			ctx := t.Context()
			path := legacyFixture(t, 1)
			r, err := rebuildSQLiteV3(ctx, path, func(s string) error {
				if s == stage {
					return syscall.ENOSPC
				}
				return nil
			})
			if !errors.Is(err, syscall.ENOSPC) || r.Installed != (stage == "renamed") {
				t.Fatalf("failure: %+v %v", r, err)
			}
			if err := verifySnapshot(ctx, r.Backup, 1); err != nil {
				t.Fatal(err)
			}
			if r.Installed {
				if err := verifyV3(ctx, path); err != nil {
					t.Fatal(err)
				}
				return
			}
			if err := verifySnapshot(ctx, path, 1); err != nil {
				t.Fatal(err)
			}
			retry, err := rebuildSQLiteV3(ctx, path, nil)
			if err != nil || retry.Backup == r.Backup {
				t.Fatalf("retry: %+v %v", retry, err)
			}
			if err := verifySnapshot(ctx, r.Backup, 1); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRebuildCrash(t *testing.T) {
	if stage := os.Getenv("ARCA_REBUILD_CHILD"); stage != "" {
		path, err := filepath.Abs("crash-fixture.db")
		if err != nil {
			t.Fatal(err)
		}
		writeLegacyFixture(t, path, 2)
		if stage == "wal" {
			db, err := sql.Open("sqlite3", path)
			if err != nil {
				t.Fatal(err)
			}
			mustExec(t, db, `PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0;
				INSERT INTO audit_log(user,action,result) VALUES('alice','wal','success')`)
			os.Exit(42)
		}
		_, err = rebuildSQLiteV3(context.Background(), path, func(s string) error {
			if s == stage {
				os.Exit(42)
			}
			return nil
		})
		t.Fatalf("missed crash point: %v", err)
	}
	for _, stage := range []string{"wal", "copy", "before-rename", "renamed"} {
		t.Run(stage, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "crash-fixture.db")
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(exe, "-test.run=^TestRebuildCrash$")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "ARCA_REBUILD_CHILD="+stage)
			output, err := cmd.CombinedOutput()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 42 {
				t.Fatalf("child: %v %s", err, output)
			}
			if stage != "renamed" {
				if _, err := rebuildSQLiteV3(t.Context(), path, nil); err != nil {
					t.Fatal(err)
				}
			}
			ds := openV3TestStore(t, path, sqliteReopenV3)
			if stage == "wal" {
				var n int
				if err := ds.db.QueryRow("SELECT count(*) FROM audit_log WHERE action='wal'").Scan(&n); err != nil || n != 1 {
					t.Fatalf("lost WAL update: %v", err)
				}
			}
		})
	}
}
