package datastore

import (
	"database/sql"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/akam1o/arca-router/internal/sqlitetest"
)

func TestVacuumPolicy(t *testing.T) {
	for _, size := range []int64{512, 4096, 65536} {
		mib := (1 << 20) / size
		for _, tc := range []struct {
			total, free, budget, want int64
			active                    bool
		}{
			{30, 15, 64, 0, false},
			{81, 16, 64, 0, false},
			{80, 16, 64, 4, false},
			{2000, 255, 64, 0, false},
			{2000, 256, 64, 4, false},
			{100, 10, 64, 2, true},
			{100, 8, 64, 0, true},
			{100, 7, 64, 0, true},
			{100, 50, 1, 1, true},
			{100, 50, 0, 0, false},
		} {
			c := vacuumCycle{remaining: tc.budget << 20, active: tc.active}
			p := sqlitePages{size: size, count: tc.total * mib, free: tc.free * mib}
			if n := c.batchPages(p); n != tc.want*mib {
				t.Fatalf("page size %d case %+v: got %d pages", size, tc, n)
			}
		}
	}
}

func seedVacuum(t *testing.T, ds *sqliteDatastore) {
	t.Helper()
	// Put free pages before a live revision, so some pages must be relocated.
	mustExec(t, ds.db, `INSERT INTO commit_history(commit_id,user,config_text)
		VALUES ('old','lab',CAST(zeroblob(20971520) AS TEXT))`)
	retentionCommit(t, ds, retentionCommand+"1", 0)
}

func vacuumPages(t *testing.T, ds *sqliteDatastore) sqlitePages {
	t.Helper()
	p, err := readSQLitePages(t.Context(), ds.db)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestVacuumYieldsToWriters(t *testing.T) {
	ds := newV3TestStore(t)
	ctx := t.Context()
	seedVacuum(t, ds)
	mustExec(t, ds.db, "DELETE FROM commit_history WHERE commit_id='old'")
	c := newVacuumCycle()
	g := ds.historyGC
	err := ds.withTx(ctx, false, func(*sql.Tx) error {
		if more, err := ds.vacuumStep(ctx, ds.db, &c); err != nil || !more || g.checkpoint.Load() != nil || c.remaining != vacuumCycleBytes {
			t.Fatalf("did not defer during write: %+v %v", c, err)
		}
		return nil
	})
	if err != nil || g.writers.Load() != 0 {
		t.Fatalf("writer did not finish: %v", err)
	}
	g.running.Store(true)
	defer g.running.Store(false)
	// Use synthetic timestamps to avoid wall-clock assertions under load.
	g.lastWrite.Store(int64(time.Since(g.started) + time.Minute))
	if more, err := ds.vacuumStep(ctx, ds.db, &c); err != nil || !more || c.remaining != vacuumCycleBytes-vacuumBusyBytes {
		t.Fatalf("expected reduced step: %+v %v", c, err)
	}
	g.lastWrite.Store(int64(time.Since(g.started) - time.Minute))
	if more, err := ds.vacuumStep(ctx, ds.db, &c); err != nil || !more || c.remaining != vacuumCycleBytes-vacuumBusyBytes-vacuumBatchBytes {
		t.Fatalf("expected full step after idle: %+v %v", c, err)
	}
}

func TestVacuumWorker(t *testing.T) {
	ds := newV3TestStore(t)
	seedVacuum(t, ds)
	before := vacuumPages(t, ds)
	ds.StartHistoryGC()
	waitForHistory(t, ds, 1, 5*time.Second)
	deadline := time.Now().Add(10 * time.Second)
	for {
		p := vacuumPages(t, ds)
		if p.free*p.size == vacuumReserve {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("worker did not reach reserve: %+v", p)
		}
		time.Sleep(10 * time.Millisecond)
	}
	g := ds.historyGC
	ds = reopenV3TestStore(t, ds)
	after := vacuumPages(t, ds)
	if after.count >= before.count || g.reclaimed.Load() < 12<<20 || after.free*after.size != vacuumReserve {
		t.Fatalf("before=%+v after=%+v reclaimed=%d", before, after, g.reclaimed.Load())
	}
	if r, v, err := ds.GetRunningWithVersion(t.Context()); err != nil || v != 2 || r.ConfigText != retentionCommand+"1" {
		t.Fatalf("lost current revision: %d %v", v, err)
	}
	if err := integrityCheck(t.Context(), ds.db); err != nil {
		t.Fatal(err)
	}
}

func TestVacuumPinnedReader(t *testing.T) {
	ds := newV3TestStore(t)
	ctx := t.Context()
	seedVacuum(t, ds)
	rows, err := ds.db.QueryContext(ctx, "SELECT seq FROM commit_history ORDER BY seq")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		t.Fatal("no reader snapshot")
	}
	if n, err := ds.pruneHistoryBatch(ctx, ds.db, &historyPolicy{}); err != nil || n != 1 {
		t.Fatalf("prune: %d %v", n, err)
	}
	cycle := newVacuumCycle()
	more, err := ds.vacuumStep(ctx, ds.db, &cycle)
	w := ds.historyGC.checkpoint.Load()
	if err != nil || more || w == nil || w.frames <= w.copied || cycle.remaining != vacuumCycleBytes {
		t.Fatalf("expected deferred vacuum: %+v %+v %v", w, cycle, err)
	}
	t.Logf("pinned reader: busy=%d frames=%d copied=%d", w.busy, w.frames, w.copied)
	id := retentionCommit(t, ds, "set system host-name live", 0)
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if more, err := ds.vacuumStep(ctx, ds.db, &cycle); err != nil || !more || cycle.remaining != vacuumCycleBytes-vacuumBatchBytes {
		t.Fatalf("expected full batch after reader closed: %+v %v", cycle, err)
	}
	if r, err := ds.GetRunning(ctx); err != nil || r.CommitID != id {
		t.Fatal("lost commit made during deferred checkpoint")
	}
}

func TestVacuumDefersDuringConfirmationAndRollback(t *testing.T) {
	ds := newV3TestStore(t)
	ctx := t.Context()
	seedVacuum(t, ds)
	mustExec(t, ds.db, "DELETE FROM commit_history WHERE commit_id='old'")
	trial := retentionCommit(t, ds, "set system host-name trial", 1)
	cycle := newVacuumCycle()
	check := func() {
		t.Helper()
		if more, err := ds.vacuumStep(ctx, ds.db, &cycle); err != nil || more || cycle.remaining != vacuumCycleBytes {
			t.Fatalf("expected suspension: %+v %v", cycle, err)
		}
	}
	check()
	if err := ds.Confirm(ctx, trial, "lab"); err != nil {
		t.Fatal(err)
	}
	release, err := ds.ReserveRollback(ctx, trial)
	if err != nil {
		t.Fatal(err)
	}
	check()
	release()
	if more, err := ds.vacuumStep(ctx, ds.db, &cycle); err != nil || !more {
		t.Fatalf("expected vacuum to resume: %v", err)
	}
}

func TestVacuumStorage(t *testing.T) {
	if os.Getenv("ARCA_SQLITE_BASELINE") != "1" {
		t.Skip("writes 100 MiB of history")
	}
	ctx := t.Context()
	ds := newV3TestStore(t)
	g := ds.historyGC
	text, _ := sqlitetest.StaticConfig(1 << 20)
	for i := 1; i <= 100; i++ {
		retentionCommit(t, ds, text(i), 0)
	}
	current := retentionCommit(t, ds, retentionCommand+"1", 0)
	report := func(stage string) {
		t.Helper()
		p := vacuumPages(t, ds)
		db, err := os.Stat(ds.dbPath)
		if err != nil {
			t.Fatal(err)
		}
		wal, err := os.Stat(ds.dbPath + "-wal")
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s db_bytes=%d wal_bytes=%d free_bytes=%d reclaimed_freelist_bytes=%d", stage,
			db.Size(), wal.Size(), p.free*p.size, g.reclaimed.Load())
	}
	checkpoint := func() {
		t.Helper()
		if ok, err := g.passiveCheckpoint(ctx, ds.db); err != nil || !ok {
			t.Fatalf("checkpoint: %v %+v", err, g.checkpoint.Load())
		}
	}
	checkpoint()
	report("before")
	var policy historyPolicy
	for {
		n, err := ds.pruneHistoryBatch(ctx, ds.db, &policy)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	checkpoint()
	report("pruned")
	before := vacuumPages(t, ds)
	for i := 1; i <= 2; i++ {
		cycle := newVacuumCycle()
		for {
			more, err := ds.vacuumStep(ctx, ds.db, &cycle)
			if err != nil {
				t.Fatal(err)
			}
			if !more {
				break
			}
			time.Sleep(historyBatchDelay)
		}
		if i == 1 {
			report("cycle1")
			if g.reclaimed.Load() != vacuumCycleBytes {
				t.Fatal("expected exactly 64 MiB from first cycle")
			}
			if more, err := ds.vacuumStep(ctx, ds.db, &cycle); more || err != nil || g.reclaimed.Load() != vacuumCycleBytes {
				t.Fatal("notification exceeded sweep budget")
			}
		}
	}
	report("cycle2")
	after := vacuumPages(t, ds)
	if after.free*after.size != vacuumReserve || after.count >= before.count {
		t.Fatalf("unexpected final page counts: %+v", after)
	}
	ds = reopenV3TestStore(t, ds)
	if err := integrityCheck(ctx, ds.db); err != nil {
		t.Fatal(err)
	}
	if r, v, err := ds.GetRunningWithVersion(ctx); err != nil || v != 101 || r.CommitID != current {
		t.Fatalf("running after vacuum: %d %v", v, err)
	}
}

func TestVacuumWriteFailure(t *testing.T) {
	ds := newV3TestStore(t)
	ctx := t.Context()
	seedVacuum(t, ds)
	mustExec(t, ds.db, "DELETE FROM commit_history WHERE commit_id='old'")
	before := vacuumPages(t, ds)
	// Restrict only the maintenance connection. The foreground connection
	// must remain writable after the maintenance transaction fails.
	db, err := sql.Open("sqlite3", sqliteFileURI(ds.dbPath)+"?mode=rw&_query_only=on&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	cycle := newVacuumCycle()
	if _, err := ds.vacuumStep(ctx, db, &cycle); err == nil {
		t.Fatal("expected maintenance write failure")
	}
	if vacuumPages(t, ds) != before || cycle.remaining != vacuumCycleBytes || ds.historyGC.reclaimed.Load() != 0 {
		t.Fatal("failed maintenance changed pages or consumed budget")
	}
	if r, v, err := ds.GetRunningWithVersion(ctx); err != nil || v != 2 || r.ConfigText != retentionCommand+"1" {
		t.Fatalf("lost committed revision: %d %v", v, err)
	}
	retentionCommit(t, ds, "set system host-name next", 0)
	if more, err := ds.vacuumStep(ctx, ds.db, &cycle); err != nil || !more {
		t.Fatalf("retry: %v", err)
	}
}

// Compare the same foreground workload with a settled freelist, toggling
// only the maintenance worker. Disable history deletion in both runs.
func TestVacuumCommitLatency(t *testing.T) {
	if os.Getenv("ARCA_SQLITE_BASELINE") != "1" {
		t.Skip("requires disposable storage for the comparison")
	}
	measureVacuumLatency(t, nil)
}

func measureVacuumLatency(t *testing.T, instrument func(*testing.T, *sql.DB) func(time.Duration)) {
	text, _ := sqlitetest.StaticConfig(4096)
	for _, name := range []string{"idle", "vacuum"} {
		t.Run(name, func(t *testing.T) {
			ds := newV3TestStore(t)
			ctx := t.Context()
			g := ds.historyGC
			unlimited := 0
			g.override = &unlimited
			mustExec(t, ds.db, `INSERT INTO commit_history(commit_id,user,config_text)
				VALUES ('old','lab',CAST(zeroblob(83886080) AS TEXT))`)
			retentionCommit(t, ds, text(0), 0)
			mustExec(t, ds.db, `DELETE FROM commit_history WHERE commit_id='old'`)
			if ok, err := g.passiveCheckpoint(ctx, ds.db); err != nil || !ok {
				t.Fatalf("initial checkpoint: %v", err)
			}
			if name == "vacuum" {
				ds.StartHistoryGC()
			}
			lock := &LockRequest{User: "lab", SessionID: "bench", Target: LockTargetCandidate}
			req := &CommitRequest{User: lock.User, SessionID: lock.SessionID}
			var samples [100]time.Duration
			var report func(time.Duration)
			if instrument != nil {
				report = instrument(t, ds.db)
			}
			for i := range samples {
				if err := ds.AcquireLock(ctx, lock); err != nil {
					t.Fatal(err)
				}
				if err := ds.SaveCandidate(ctx, lock.SessionID, text(i+1)); err != nil {
					t.Fatal(err)
				}
				start := time.Now()
				_, err := ds.Commit(ctx, req)
				samples[i] = time.Since(start)
				if report != nil {
					report(samples[i])
				}
				if err != nil {
					t.Fatal(err)
				}
				// Give the background writer a window between transactions.
				time.Sleep(15 * time.Millisecond)
			}
			reclaimed := g.reclaimed.Load()
			if (name == "vacuum") != (reclaimed > 0) {
				t.Fatalf("unexpected vacuum progress: %d", reclaimed)
			}
			slices.Sort(samples[:])
			t.Logf("worker=%s commit_p50=%s commit_p99=%s reclaimed_bytes=%d", name, samples[49], samples[98], reclaimed)
			ds = reopenV3TestStore(t, ds)
			if r, v, err := ds.GetRunningWithVersion(ctx); err != nil || v != 102 || r.ConfigText != text(100) {
				t.Fatalf("unexpected final version %d: %v", v, err)
			}
		})
	}
}
