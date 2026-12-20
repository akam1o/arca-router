package datastore

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/akam1o/arca-router/internal/commitpolicy"
	"github.com/akam1o/arca-router/internal/sqlitetest"
	"github.com/akam1o/arca-router/pkg/config"
)

// Start with a backlog, as on the first boot after a rebuild. Rotate the
// order so the same profile does not always hit a cold or saturated disk.
func TestMaintenanceComparison(t *testing.T) {
	if os.Getenv("ARCA_SQLITE_COMPARISON") != "1" {
		t.Skip("writes multiple GiB; use disposable storage")
	}
	modes := []string{"v2", "v3", "worker"}
	for round := range modes {
		for i := range modes {
			mode := modes[(i+round)%len(modes)]
			t.Run(mode, func(t *testing.T) {
				measureMaintenance(t, mode, 1<<20, 1000, 200)
			})
		}
	}
}

func TestMaintenanceLarge(t *testing.T) {
	if os.Getenv("ARCA_SQLITE_LARGE") != "1" {
		t.Skip("writes 2 GiB of 10 MiB revisions")
	}
	measureMaintenance(t, "default", 10<<20, 200, 100)
}

func TestMaintenanceRunningPolicy(t *testing.T) {
	if os.Getenv("ARCA_SQLITE_RUNNING_POLICY") != "1" {
		t.Skip("requires disposable storage for the default policy comparison")
	}
	measureMaintenance(t, "default", 1<<20, 1000, 200)
}

func TestMaintenanceLargeOverride(t *testing.T) {
	if os.Getenv("ARCA_SQLITE_LARGE_OVERRIDE") != "1" {
		t.Skip("requires disposable storage for the 10 MiB override comparison")
	}
	measureMaintenance(t, "override", 10<<20, 200, 100)
}

// Change the route body itself, so the unchanged-body cache cannot help.
// As in NETCONF, parse the exact candidate before handing it to Commit.
func TestMaintenanceValidated(t *testing.T) {
	if os.Getenv("ARCA_SQLITE_VALIDATED") != "1" {
		t.Skip("parses 300 MiB of candidates")
	}
	ds := newV3TestStore(t)
	ctx := t.Context()
	text, _ := sqlitetest.StaticConfig(1 << 20)
	lock := &LockRequest{Target: LockTargetCandidate, User: "lab", SessionID: "validated"}
	req := &CommitRequest{User: lock.User, SessionID: lock.SessionID}
	ds.StartHistoryGC()
	var elapsed []time.Duration
	for i := 1; i <= 300; i++ {
		value := strings.Replace(text(i), "192.0.2.2", []string{"192.0.2.3", "192.0.2.4"}[i%2], 1)
		if err := ds.AcquireLock(ctx, lock); err != nil {
			t.Fatal(err)
		}
		if err := ds.SaveCandidate(ctx, lock.SessionID, value); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.NewParser(strings.NewReader(value)).Parse()
		if err != nil {
			t.Fatal(err)
		}
		bound := commitpolicy.New(value, cfg).Bind(ctx)
		start := time.Now()
		id, err := ds.Commit(bound, req)
		elapsed = append(elapsed, time.Since(start))
		if err != nil {
			t.Fatal(err)
		}
		if p := ds.historyGC.policy.Load(); p == nil || p.id != id || p.limit != 100 {
			t.Fatal("missing validated policy")
		}
	}
	start := time.Now()
	waitForHistory(t, ds, 100, time.Minute)
	slices.Sort(elapsed)
	t.Logf("commit_p99=%v drain=%v", elapsed[296], time.Since(start))
	ds = reopenV3TestStore(t, ds)
	if r, v, err := ds.GetRunningWithVersion(ctx); err != nil || v != 300 || r.ConfigText != strings.Replace(text(300), "192.0.2.2", "192.0.2.3", 1) {
		t.Fatalf("reopen version=%d: %v", v, err)
	}
}

// Cross the real five-minute budget boundary while committing and observing
// status. No synthetic tick, forced checkpoint or manual vacuum is used.
func TestMaintenanceSweep(t *testing.T) {
	if os.Getenv("ARCA_SQLITE_SWEEP") != "1" {
		t.Skip("requires over five minutes and disposable storage")
	}
	measureSweeps(t, 1)
}

func TestMaintenanceRepeatedSweeps(t *testing.T) {
	if os.Getenv("ARCA_SQLITE_REPEATED_SWEEPS") != "1" {
		t.Skip("requires over ten minutes and disposable storage")
	}
	measureSweeps(t, 2)
}

func measureSweeps(t *testing.T, renewals int) {
	ds := newV3TestStore(t)
	limit := 5
	ds.historyGC.override = &limit
	text, _ := sqlitetest.StaticConfig(10 << 20)
	seed := 22 + (renewals-1)*8
	for i := 1; i <= seed; i++ {
		retentionCommit(t, ds, text(i), 0)
	}
	start := time.Now()
	ds.StartHistoryGC()
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	version := uint64(seed)
	budgets := make([]uint64, renewals+1)
	for now := range tick.C {
		version++
		retentionCommit(t, ds, text(int(version)), 0)
		s, err := ds.SQLiteStatus(t.Context())
		if err != nil || s.Version != version || s.Failures != 0 || !s.WorkerRunning {
			t.Fatalf("status: %+v %v", s, err)
		}
		cycle := min(int(time.Since(start)/historySweepInterval), renewals)
		budgets[cycle] = s.ReclaimedBytes
		if s.ReclaimedBytes > uint64(cycle+1)*vacuumCycleBytes {
			t.Fatal("notifications reset budget early")
		}
		if s.ReclaimedBytes == uint64(renewals+1)*vacuumCycleBytes || now.Sub(start) > time.Duration(renewals)*historySweepInterval+time.Minute {
			break
		}
	}
	waitForHistory(t, ds, uint64(limit), time.Minute)
	t.Logf("elapsed=%s version=%d cumulative_bytes=%v", time.Since(start), version, budgets)
	for i, total := range budgets {
		if total != uint64(i+1)*vacuumCycleBytes {
			t.Fatalf("incomplete vacuum cycle %d", i)
		}
	}
	ds = reopenV3TestStore(t, ds)
	if r, v, err := ds.GetRunningWithVersion(t.Context()); err != nil || v != version || r.ConfigText != text(int(version)) {
		t.Fatalf("lost current version=%d: %v", v, err)
	}
	if err := integrityCheck(t.Context(), ds.db); err != nil {
		t.Fatal(err)
	}
}

func measureMaintenance(t *testing.T, mode string, size, count, seed int) {
	t.Helper()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "config.db")
	var ds *sqliteDatastore
	if mode == "v2" {
		ds = openSQLiteDatastoreForTest(t, path)
	} else {
		ds = openV3TestStore(t, path, sqliteCreateV3)
	}
	active := mode == "worker" || mode == "default" || mode == "override"
	if mode == "worker" || mode == "override" {
		limit := 100
		ds.historyGC.override = &limit
	}
	started := time.Now()
	text, _ := sqlitetest.StaticConfig(size)
	lock := &LockRequest{Target: LockTargetCandidate, User: "lab", SessionID: "comparison"}
	req := &CommitRequest{User: lock.User, SessionID: lock.SessionID}
	var last string
	var elapsed []time.Duration
	for i := 1; i <= count; i++ {
		if active && i == seed+1 {
			ds.StartHistoryGC()
			// Establish a freelist before timing writes. The worker alone
			// decides when it can vacuum between further history deletes.
			waitForHistory(t, ds, 100, time.Minute)
		}
		if err := ds.AcquireLock(ctx, lock); err != nil {
			t.Fatal(err)
		}
		if err := ds.SaveCandidate(ctx, lock.SessionID, text(i)); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		id, err := ds.Commit(ctx, req)
		d := time.Since(start)
		if err != nil {
			t.Fatalf("commit %d: %v", i, err)
		}
		last = id
		if i > seed {
			elapsed = append(elapsed, d)
			time.Sleep(15 * time.Millisecond)
		}
	}
	finished := time.Now()
	var deleted, reclaimed uint64
	want := count
	if active {
		g := ds.historyGC
		deleted, reclaimed = g.deleted.Load(), g.reclaimed.Load()
		want = 100
		waitForHistory(t, ds, uint64(want), 4*time.Minute)
	}
	s, err := ds.SQLiteStatus(ctx)
	if err != nil || s.Failures != 0 || s.Revisions != uint64(want) {
		t.Fatalf("final status: %+v %v", s, err)
	}
	slices.Sort(elapsed)
	t.Logf("mode=%s size=%d writes=%d duration=%v p50=%v p99=%v max=%v deleted_during=%d reclaimed_during=%d busy=%d drain=%v db=%d wal=%d free=%d",
		mode, size, count, finished.Sub(started), elapsed[len(elapsed)/2-1], elapsed[len(elapsed)*99/100-1],
		elapsed[len(elapsed)-1], deleted, reclaimed, s.BusyRetries, time.Since(finished), s.DatabaseBytes, s.WALBytes, s.FreeBytes)
	if mode == "worker" && (deleted <= uint64(seed-100) || reclaimed == 0) {
		t.Error("missing maintenance overlap")
	}
	if err := ds.Close(); err != nil {
		t.Fatal(err)
	}
	if mode == "v2" {
		ds = openSQLiteDatastoreForTest(t, path)
	} else {
		ds = openV3TestStore(t, path, sqliteReopenV3)
	}
	if err := integrityCheck(ctx, ds.db); err != nil {
		t.Fatal(err)
	}
	if r, v, err := ds.GetRunningWithVersion(ctx); err != nil || v != uint64(count) || r.CommitID != last || r.ConfigText != text(count) {
		t.Fatalf("lost current version=%d: %v", v, err)
	}
	if active {
		var n int
		if err := ds.db.QueryRow(`SELECT count(*) FROM commit_history WHERE seq BETWEEN ? AND ? AND config_size_bytes=?`,
			count-want+1, count, size).Scan(&n); err != nil || n != want {
			t.Fatalf("retained %d of %d: %v", n, want, err)
		}
	}
}

func TestMaintenanceCrash(t *testing.T) {
	const name = "maintenance-crash.db"
	if stage := os.Getenv("ARCA_MAINTENANCE_CHILD"); stage != "" {
		path, err := filepath.Abs(name)
		if err != nil {
			t.Fatal(err)
		}
		ds := openV3TestStore(t, path, sqliteCreateV3)
		seedVacuum(t, ds)
		if stage == "pending" {
			retentionCommit(t, ds, "set system host-name trial", 1)
			mustExec(t, ds.db, "UPDATE pending_confirmation SET deadline_ns=1")
		} else {
			if n, err := ds.pruneHistoryBatch(t.Context(), ds.db, &historyPolicy{}); err != nil || n != 1 {
				t.Fatalf("prune: %d %v", n, err)
			}
			if stage == "vacuum" {
				if n, err := ds.vacuumBatch(t.Context(), ds.db, newVacuumCycle()); err != nil || n != vacuumBatchBytes {
					t.Fatalf("vacuum: %d %v", n, err)
				}
			}
		}
		// Leave the WAL and an uncommitted write behind, bypassing Close.
		mustExec(t, ds.db, `BEGIN IMMEDIATE; DELETE FROM running_config;`)
		os.Exit(42)
	}
	for _, stage := range []string{"pending", "pruned", "vacuum"} {
		t.Run(stage, func(t *testing.T) {
			dir := t.TempDir()
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestMaintenanceCrash$")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "ARCA_MAINTENANCE_CHILD="+stage)
			out, err := cmd.CombinedOutput()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 42 {
				t.Fatalf("child: %v %s", err, out)
			}
			ds := openV3TestStore(t, filepath.Join(dir, name), sqliteReopenV3)
			ctx := t.Context()
			if err := ds.CleanupEphemeralState(ctx); err != nil {
				t.Fatal(err)
			}
			want := uint64(2)
			if stage == "pending" {
				p, err := ds.PendingConfirmation(ctx)
				if err != nil || p == nil || p.Deadline.UnixNano() != 1 {
					t.Fatalf("pending recovery: %v", err)
				}
				if err := ds.Expire(ctx, *p); err != nil {
					t.Fatal(err)
				}
				want = 4
			}
			ds.StartHistoryGC()
			waitForHistory(t, ds, 1, 5*time.Second)
			if r, v, err := ds.GetRunningWithVersion(ctx); err != nil || v != want || r.ConfigText != retentionCommand+"1" {
				t.Fatalf("recovered version=%d want=%d err=%v", v, want, err)
			}
			if err := integrityCheck(ctx, ds.db); err != nil {
				t.Fatal(err)
			}
		})
	}
}
