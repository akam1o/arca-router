package datastore

import (
	"context"
	"fmt"
	"os"
)

// SQLiteStatusSource is optional; remote datastores have no local SQLite files.
type SQLiteStatusSource interface {
	SQLiteStatus(context.Context) (SQLiteStatus, error)
}

type SQLiteStatus struct {
	Schema                                             uint32
	Version, Revisions, MaxConfigurations              uint64
	StartupOverride, Pending, WorkerRunning            bool
	DatabaseBytes, WALBytes, FreeBytes                 uint64
	Deleted, ReclaimedBytes, BusyRetries, Failures     uint64
	CheckpointObserved                                 bool
	CheckpointBusy, CheckpointFrames, CheckpointCopied int64
}

// SQLiteStatus uses a single read statement for revision and policy. Avoid
// BeginTx: the datastore uses BEGIN IMMEDIATE even for read-only transactions.
// File lengths and worker counters are independent point-in-time observations.
func (ds *sqliteDatastore) SQLiteStatus(ctx context.Context) (SQLiteStatus, error) {
	s := SQLiteStatus{Schema: 2}
	reader := ds.statusDB
	if reader == nil {
		reader = ds.db
	}
	query := `SELECT coalesce((SELECT id FROM running_config WHERE is_current=1),0),
		(SELECT count(*) FROM commit_history),
		EXISTS(SELECT 1 FROM candidate_configs WHERE session_id=?), '', ''`
	key := confirmationSlot
	g := ds.historyGC
	if g != nil {
		s.Schema = 3
		key = ""
		if g.override != nil {
			s.StartupOverride = true
			s.MaxConfigurations = uint64(*g.override)
		} else if p := g.policy.Load(); p != nil {
			key = p.id
			s.MaxConfigurations = uint64(p.limit)
		}
		query = `SELECT coalesce(h.seq,0), (SELECT count(*) FROM commit_history),
			EXISTS(SELECT 1 FROM pending_confirmation), coalesce(r.commit_id,''),
			CASE WHEN h.commit_id<>? AND NOT ? THEN h.config_text ELSE '' END
			FROM (SELECT 1) LEFT JOIN running_config r ON r.id=1
			LEFT JOIN commit_history h ON h.commit_id=r.commit_id`
	}
	var id, text string
	args := []any{key}
	if g != nil {
		args = append(args, s.StartupOverride)
	}
	err := reader.QueryRowContext(ctx, query, args...).Scan(&s.Version, &s.Revisions, &s.Pending, &id, &text)
	if err != nil {
		return SQLiteStatus{}, err
	}
	if g != nil {
		if s.Version == 0 && (id != "" || s.Revisions != 0) {
			return SQLiteStatus{}, fmt.Errorf("invalid SQLite running reference")
		}
		if !s.StartupOverride && (id == "" || key != id) {
			limit, err := runningLimit(text)
			if err != nil {
				return SQLiteStatus{}, fmt.Errorf("invalid SQLite retention policy")
			}
			s.MaxConfigurations = uint64(limit)
		}
		s.WorkerRunning = g.running.Load()
		s.Deleted, s.ReclaimedBytes = g.deleted.Load(), g.reclaimed.Load()
		s.BusyRetries, s.Failures = g.busy.Load(), g.failures.Load()
		if w := g.checkpoint.Load(); w != nil {
			s.CheckpointObserved = true
			s.CheckpointBusy, s.CheckpointFrames, s.CheckpointCopied = w.busy, w.frames, w.copied
		}
	}
	p, err := readSQLitePages(ctx, reader)
	if err != nil {
		return SQLiteStatus{}, err
	}
	s.FreeBytes = uint64(p.size * p.free)
	if ds.dbPath != ":memory:" {
		db, err := os.Stat(ds.dbPath)
		if err != nil {
			return SQLiteStatus{}, err
		}
		s.DatabaseBytes = uint64(db.Size())
		if wal, err := os.Stat(ds.dbPath + "-wal"); err == nil {
			s.WALBytes = uint64(wal.Size())
		} else if !os.IsNotExist(err) {
			return SQLiteStatus{}, err
		}
	}
	return s, nil
}
