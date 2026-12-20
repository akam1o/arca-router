package datastore

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestSQLiteOwnedStartup(t *testing.T) {
	for _, version := range []int{0, 1, 2} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "router.db")
			if version != 0 {
				writeLegacyFixture(t, path, version)
			}
			cfg := &Config{Backend: BackendSQLite, SQLitePath: path}
			for range 2 {
				store, lock, err := NewOwnedDatastore(cfg)
				if err != nil {
					t.Fatal(err)
				}
				ds := store.(*sqliteDatastore)
				if !ds.v3 || ds.historyGC.running.Load() {
					t.Fatal("startup must select schema 3 and leave GC stopped")
				}
				if other, err := NewDatastore(cfg); err == nil {
					_ = other.Close()
					t.Fatal("opened database held by another owner")
				}
				if version != 0 {
					current, v, err := ds.GetRunningWithVersion(t.Context())
					if err != nil || v != 11 || current.CommitID != "current" {
						t.Fatalf("version %d: %v", v, err)
					}
				}
				if err := ds.Close(); err != nil {
					t.Fatal(err)
				}
				if err := lock.Close(); err != nil {
					t.Fatal(err)
				}
			}
			backups, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".arca-rebuild-*", "backup.db"))
			if err != nil || len(backups) != min(version, 1) {
				t.Fatalf("unexpected backups: %v %v", backups, err)
			}
			if version != 0 {
				if err := verifySnapshot(t.Context(), backups[0], version); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestSQLiteStartupRefusesUnknownState(t *testing.T) {
	for _, tc := range []struct {
		name string
		ddl  string
	}{
		{"unknown", "CREATE TABLE unrelated(x)"},
		{"incomplete", "CREATE TABLE schema_version(version); INSERT INTO schema_version VALUES(2)"},
		{"extra-trigger", schemaV3 + `CREATE TRIGGER unexpected AFTER INSERT ON audit_log BEGIN DELETE FROM audit_log; END`},
		{"mixed-version", schemaV3 + `INSERT INTO schema_version(version) VALUES(1)`},
		{"orphan-wal", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "router.db")
			file := path
			if tc.ddl == "" {
				file += "-wal"
				if err := os.WriteFile(file, []byte("unapplied"), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				db := openMigrationTestDB(t, path)
				mustExec(t, db, "PRAGMA auto_vacuum=INCREMENTAL; PRAGMA journal_mode=WAL; "+tc.ddl)
				closeDB(t, db)
			}
			before, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			cfg := &Config{Backend: BackendSQLite, SQLitePath: path}
			if ds, err := NewDatastore(cfg); err == nil {
				_ = ds.Close()
				t.Fatal("accepted inconsistent database")
			} else if tc.name == "incomplete" && !errors.Is(err, ErrSQLiteMigration) {
				t.Fatalf("expected a migration failure: %v", err)
			}
			after, err := os.ReadFile(file)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("modified source: %v", err)
			}
			lock, err := AcquireSQLiteProcessLock(path)
			if err != nil {
				t.Fatal(err)
			}
			_ = lock.Close()
		})
	}
}
