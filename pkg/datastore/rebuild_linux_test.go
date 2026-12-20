package datastore

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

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
