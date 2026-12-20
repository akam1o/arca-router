package datastore

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/akam1o/arca-router/internal/sqlitetest"
)

// Force WAL growth on an isolated filesystem. An already allocated WAL
// could otherwise make the write succeed even with no free blocks.
func TestMaintenanceFullFilesystem(t *testing.T) {
	if os.Getenv("ARCA_SQLITE_FULL_TEST") != "1" {
		t.Skip("requires isolated 8 MiB tmpfs")
	}
	for _, stage := range []string{"commit", "prune", "expire"} {
		t.Run(stage, func(t *testing.T) {
			ctx := t.Context()
			ds := newV3TestStore(t)
			dir := filepath.Dir(ds.dbPath)
			var fs syscall.Statfs_t
			if err := syscall.Statfs(dir, &fs); err != nil || fs.Type != 0x01021994 || fs.Blocks*uint64(fs.Bsize) != 8<<20 {
				t.Fatal("expected disposable 8 MiB tmpfs")
			}
			text, _ := sqlitetest.StaticConfig(128 << 10)
			first := retentionCommit(t, ds, text(1), 0)
			var minutes uint32
			if stage == "expire" {
				minutes = 1
			}
			current := retentionCommit(t, ds, retentionCommand+"1", minutes)
			if stage == "expire" {
				mustExec(t, ds.db, "UPDATE pending_confirmation SET deadline_ns=1")
			}
			if stage == "commit" {
				if err := ds.AcquireLock(ctx, &LockRequest{User: "lab", SessionID: "test", Target: LockTargetCandidate}); err != nil {
					t.Fatal(err)
				}
				if err := ds.SaveCandidate(ctx, "test", text(3)); err != nil {
					t.Fatal(err)
				}
			}
			if err := truncateWAL(ctx, ds.db); err != nil {
				t.Fatal(err)
			}
			filler := filepath.Join(dir, "filler")
			if err := os.WriteFile(filler, make([]byte, 8<<20), 0600); !errors.Is(err, syscall.ENOSPC) {
				t.Fatalf("expected ENOSPC: %v", err)
			}
			var err error
			switch stage {
			case "commit":
				_, err = ds.Commit(ctx, &CommitRequest{User: "lab", SessionID: "test"})
			case "prune":
				_, err = ds.pruneHistoryBatch(ctx, ds.db, &historyPolicy{})
			case "expire":
				err = ds.Expire(ctx, PendingCommit{CommitID: current, PreviousID: first})
			}
			if err == nil || !strings.Contains(err.Error(), "database or disk is full") {
				t.Fatalf("expected SQLITE_FULL: %v", err)
			}
			t.Logf("%s: %v", stage, err)
			if err := os.Remove(filler); err != nil {
				t.Fatal(err)
			}
			ds = reopenV3TestStore(t, ds)
			if err := ds.CleanupEphemeralState(ctx); err != nil {
				t.Fatal(err)
			}
			if r, v, err := ds.GetRunningWithVersion(ctx); err != nil || v != 2 || r.CommitID != current || r.ConfigText != retentionCommand+"1" {
				t.Fatalf("lost current: %d %v", v, err)
			}
			if r, err := ds.GetCommit(ctx, first); err != nil || r.ConfigText != text(1) {
				t.Fatalf("lost previous: %v", err)
			}
			want := text(3)
			if stage == "expire" {
				p, err := ds.PendingConfirmation(ctx)
				if err != nil || p == nil || p.CommitID != current || p.PreviousID != first {
					t.Fatalf("lost pending: %v", err)
				}
				if err := ds.Expire(ctx, *p); err != nil {
					t.Fatal(err)
				}
				want = text(1)
			} else {
				if stage == "prune" {
					if n, err := ds.pruneHistoryBatch(ctx, ds.db, &historyPolicy{}); err != nil || n != 1 {
						t.Fatalf("retry: %d %v", n, err)
					}
				}
				retentionCommit(t, ds, want, 0)
			}
			if r, v, err := ds.GetRunningWithVersion(ctx); err != nil || v != 3 || r.ConfigText != want {
				t.Fatalf("retry version: %d %v", v, err)
			}
			if err := integrityCheck(ctx, ds.db); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Run only inside a private mount namespace with a disposable small tmpfs.
func TestRebuildFullFilesystem(t *testing.T) {
	if os.Getenv("ARCA_SQLITE_FULL_TEST") != "1" {
		t.Skip("requires isolated 8 MiB tmpfs")
	}
	path := legacyFixture(t, 2)
	dir := filepath.Dir(path)
	var fs syscall.Statfs_t
	if err := syscall.Statfs(dir, &fs); err != nil || fs.Type != 0x01021994 || fs.Blocks*uint64(fs.Bsize) != 8<<20 {
		t.Fatal("expected disposable 8 MiB tmpfs")
	}
	ctx := t.Context()
	filler := filepath.Join(dir, "filler")
	var full bool
	r, err := rebuildSQLiteV3(ctx, path, func(stage string) error {
		if stage == "backup" {
			if err := os.WriteFile(filler, make([]byte, 8<<20), 0600); !errors.Is(err, syscall.ENOSPC) {
				t.Fatalf("expected ENOSPC, got %v", err)
			}
			full = true
		}
		return nil
	})
	if !full || err == nil || r.Installed || r.Backup == "" {
		t.Fatalf("expected failure with durable backup: %+v %v", r, err)
	}
	t.Logf("rebuild on full tmpfs: %v", err)
	if err := os.Remove(filler); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{path, r.Backup} {
		if err := verifySnapshot(ctx, file, 2); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Statfs(dir, &fs); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filler, make([]byte, (fs.Bavail-8)*uint64(fs.Bsize)), 0600); err != nil {
		t.Fatal(err)
	}
	if retry, err := rebuildSQLiteV3(ctx, path, nil); err == nil || !strings.Contains(err.Error(), "insufficient free space") || retry.Backup != "" {
		t.Fatalf("expected preflight refusal: %+v %v", retry, err)
	}
	if err := os.Remove(filler); err != nil {
		t.Fatal(err)
	}
	if retry, err := rebuildSQLiteV3(ctx, path, nil); err != nil || !retry.Installed || retry.Backup == r.Backup {
		t.Fatalf("retry: %+v %v", retry, err)
	}
}
