package datastore

import (
	"os"
	"testing"
)

// TestOfflineLabRebuild runs between the two daemon versions in the
// disposable namespace. Never take a database path from the environment.
func TestOfflineLabRebuild(t *testing.T) {
	if os.Getenv("ARCA_SQLITE_OFFLINE_LAB") != "1" {
		t.Skip("only for sqlite-upgrade-lab.py")
	}
	if wd, err := os.Getwd(); err != nil || wd != "/run/lab" {
		t.Fatal("expected isolated lab directory")
	}
	result, err := rebuildSQLiteV3(t.Context(), "/run/lab/router.db", nil)
	if err != nil || !result.Installed {
		t.Fatalf("offline rebuild: installed=%t err=%v", result.Installed, err)
	}
}
