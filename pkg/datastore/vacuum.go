package datastore

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

const (
	vacuumMinFree    = 16 << 20
	vacuumLargeFree  = 256 << 20
	vacuumReserve    = 8 << 20
	vacuumBatchBytes = 4 << 20
	vacuumBusyBytes  = 512 << 10
	vacuumCycleBytes = 64 << 20
)

type sqlitePages struct {
	size, count, free int64
}

func readSQLitePages(ctx context.Context, q sqliteRowQuery) (sqlitePages, error) {
	var p sqlitePages
	err := q.QueryRowContext(ctx, `SELECT page_size, page_count, freelist_count
		FROM pragma_page_size, pragma_page_count, pragma_freelist_count`).Scan(&p.size, &p.count, &p.free)
	if err != nil {
		return p, err
	}
	if p.size < 512 || p.size > 65536 || p.free < 0 || p.free > p.count {
		return p, fmt.Errorf("invalid SQLite page statistics")
	}
	return p, nil
}

// The thresholds start a cycle. Once started, continue to the reuse reserve
// or the cycle budget. Commit notifications do not reset the budget.
type vacuumCycle struct {
	remaining     int64
	active        bool
	checkpointDue bool
}

func newVacuumCycle() vacuumCycle {
	return vacuumCycle{remaining: vacuumCycleBytes, checkpointDue: true}
}

func (c vacuumCycle) batchPages(p sqlitePages) int64 {
	free := p.free * p.size
	if !c.active && free < vacuumLargeFree && (free < vacuumMinFree || p.free*5 < p.count) {
		return 0
	}
	return max(0, min(vacuumBatchBytes, c.remaining, free-vacuumReserve)/p.size)
}

type walCheckpoint struct {
	busy, frames, copied int64
}

func (w walCheckpoint) complete() bool {
	// PASSIVE can report busy=0 with outstanding frames behind a reader.
	return w.busy == 0 && w.frames >= 0 && w.frames == w.copied
}

func (g *historyGC) passiveCheckpoint(ctx context.Context, db *sql.DB) (bool, error) {
	var w walCheckpoint
	err := db.QueryRowContext(ctx, "PRAGMA main.wal_checkpoint(PASSIVE)").Scan(&w.busy, &w.frames, &w.copied)
	if err != nil {
		return false, err
	}
	g.checkpoint.Store(&w)
	return w.complete(), nil
}

// Wait outside SQLite, without holding a reservation. Rechecking the count
// handles stale notifications. Returning to the 100 ms timer immediately
// on every collision can repeatedly miss short gaps between writers.
func (g *historyGC) waitForWriters(ctx context.Context) bool {
	if g.writers.Load() == 0 {
		return true
	}
	timer := time.NewTimer(75 * time.Millisecond)
	defer timer.Stop()
	for g.writers.Load() != 0 {
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return false
		case <-g.writerIdle:
		}
	}
	return true
}

// Run at most one step on the existing worker. A partial checkpoint leaves
// maintenance pending for the next notification or sweep, without spinning.
func (ds *sqliteDatastore) vacuumStep(ctx context.Context, db *sql.DB, c *vacuumCycle) (bool, error) {
	g := ds.historyGC
	if g == nil {
		return false, nil
	}
	if !g.waitForWriters(ctx) {
		return true, nil
	}
	p, err := readSQLitePages(ctx, db)
	if err != nil {
		return false, err
	}
	eligible := c.batchPages(p) > 0
	if !eligible {
		c.active = false
		if !c.checkpointDue {
			return false, nil
		}
	}
	if pending, err := ds.pendingConfirmation(ctx, db); err != nil || pending != nil {
		return false, err
	}
	complete, err := g.passiveCheckpoint(ctx, db)
	c.checkpointDue = !complete
	if err != nil || !complete || !eligible {
		return false, err
	}
	// Check again after checkpoint I/O. Cap just this transaction when
	// writes are frequent; keep the remaining cycle budget intact.
	if !g.waitForWriters(ctx) {
		return true, nil
	}
	step := *c
	if g.running.Load() && time.Since(g.started)-time.Duration(g.lastWrite.Load()) < historyBatchDelay {
		step.remaining = min(step.remaining, vacuumBusyBytes)
	}
	if !g.reservations.TryLock() {
		return false, nil
	}
	reclaimed, err := ds.vacuumBatch(ctx, db, step)
	g.reservations.Unlock()
	if err != nil || reclaimed == 0 {
		return false, err
	}
	// Account for the committed pages even if checkpointing then fails.
	c.remaining -= reclaimed
	c.active = c.remaining > 0
	g.reclaimed.Add(uint64(reclaimed))
	complete, err = g.passiveCheckpoint(ctx, db)
	c.checkpointDue = !complete
	return complete && c.active, err
}

func (ds *sqliteDatastore) vacuumBatch(ctx context.Context, db *sql.DB, c vacuumCycle) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if pending, err := ds.pendingConfirmation(ctx, tx); err != nil || pending != nil {
		return 0, err
	}
	before, err := readSQLitePages(ctx, tx)
	if err != nil {
		return 0, err
	}
	n := c.batchPages(before)
	if n == 0 {
		return 0, nil // SQLite treats incremental_vacuum(0) as unlimited.
	}
	// SQLite emits a result row for each step. Exec may stop after the first
	// row; drain the statement to SQLITE_DONE before inspecting the freelist.
	rows, err := tx.QueryContext(ctx, fmt.Sprintf("PRAGMA main.incremental_vacuum(%d)", n))
	if err != nil {
		return 0, err
	}
	for rows.Next() {
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	after, err := readSQLitePages(ctx, tx)
	if err != nil {
		return 0, err
	}
	pages := before.free - after.free
	if pages <= 0 || pages > n || after.free*after.size < vacuumReserve {
		return 0, fmt.Errorf("unexpected SQLite incremental vacuum progress")
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return pages * before.size, nil
}
