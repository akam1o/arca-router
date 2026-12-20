package datastore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/akam1o/arca-router/pkg/config"
)

const (
	historyBatchRows     = 10
	historyBatchBytes    = 16 << 20
	historyBatchDelay    = 100 * time.Millisecond
	historySweepInterval = 5 * time.Minute
)

type historyGC struct {
	// Only the worker updates this entry. Never keep the configuration
	// (which may contain credentials) live between sweeps.
	bodyDigest atomic.Pointer[[sha256.Size]byte]
	writers    atomic.Int32
	writerIdle chan struct{}
	lastWrite  atomic.Int64
	started    time.Time
	running    atomic.Bool
	deleted    atomic.Uint64
	failures   atomic.Uint64
	policy     atomic.Pointer[historyPolicy]
	checkpoint atomic.Pointer[walCheckpoint]
	reclaimed  atomic.Uint64
	busy       atomic.Uint64
	override   *int
	wake       chan struct{}
	// Readers hold a reservation across prepare/apply/persist. GC never
	// waits for an engine operation while holding a SQLite transaction.
	reservations sync.RWMutex
	mu           sync.Mutex
	cancel       context.CancelFunc
	done         chan struct{}
	closed       bool
}

func newHistoryGC(override *int) *historyGC {
	g := &historyGC{
		wake: make(chan struct{}, 1), done: make(chan struct{}),
		writerIdle: make(chan struct{}, 1), started: time.Now(),
	}
	if override != nil {
		n := *override
		g.override = &n
	}
	return g
}

// UsesRunningRetention reports whether a prepared commit should retain
// the serialized candidate until the datastore can compare its bytes.
func (ds *sqliteDatastore) UsesRunningRetention() bool {
	return ds.historyGC != nil && ds.historyGC.override == nil
}

// StartHistoryGC is called only after startup recovery and initial apply.
// Schema 2 never gets a worker, even with a command-line override.
func (ds *sqliteDatastore) StartHistoryGC() {
	g := ds.historyGC
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed || g.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	g.cancel = cancel
	go ds.runHistoryGC(ctx)
	ds.notifyHistoryGC()
}

func (g *historyGC) stop() {
	g.mu.Lock()
	g.closed = true
	cancel := g.cancel
	g.mu.Unlock()
	if cancel != nil {
		cancel()
		<-g.done
	}
}

func (ds *sqliteDatastore) notifyHistoryGC() {
	if g := ds.historyGC; g != nil {
		select {
		case g.wake <- struct{}{}:
		default:
		}
	}
}

// ReserveRollback checks the target while pruning is excluded. No SQL
// transaction or database connection is retained across device application.
func (ds *sqliteDatastore) ReserveRollback(ctx context.Context, id string) (func(), error) {
	g := ds.historyGC
	if g == nil {
		_, err := ds.GetCommit(ctx, id)
		return func() {}, err
	}
	g.reservations.RLock()
	release := sync.OnceFunc(func() {
		g.reservations.RUnlock()
		ds.notifyHistoryGC()
	})
	var found int
	err := ds.db.QueryRowContext(ctx, "SELECT 1 FROM commit_history WHERE commit_id=?", id).Scan(&found)
	if err != nil {
		release()
		if err == sql.ErrNoRows {
			return nil, NewError(ErrCodeNotFound, "commit not found", nil)
		}
		return nil, err
	}
	return release, nil
}

func (ds *sqliteDatastore) runHistoryGC(ctx context.Context) {
	g := ds.historyGC
	defer close(g.done)
	db, err := sql.Open("sqlite3", sqliteFileURI(ds.dbPath)+"?mode=rw&_foreign_keys=on&_synchronous=FULL&_busy_timeout=75&_txlock=immediate")
	if err != nil {
		g.failures.Add(1)
		slog.Warn("SQLite history maintenance unavailable")
		return
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	g.running.Store(true)
	defer g.running.Store(false)
	ticker := time.NewTicker(historySweepInterval)
	defer ticker.Stop()
	var policy historyPolicy
	cycle := newVacuumCycle()
	delay := historyBatchDelay
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			cycle = newVacuumCycle()
		case <-g.wake:
		}
		deleted, err := ds.pruneHistoryBatch(ctx, db, &policy)
		more := deleted > 0
		if more {
			g.deleted.Add(uint64(deleted))
			cycle.checkpointDue = true
		} else if err == nil {
			more, err = ds.vacuumStep(ctx, db, &cycle)
		}
		if ctx.Err() != nil {
			return
		}
		busy := sqliteBusy(err)
		if busy {
			g.busy.Add(1)
			delay = min(delay, time.Second)
			ds.notifyHistoryGC()
		} else if err != nil {
			g.failures.Add(1)
			// Never log config text, parser errors or SQL arguments.
			slog.Warn("SQLite history maintenance deferred", "retry", delay)
			ds.notifyHistoryGC()
		} else {
			delay = historyBatchDelay
			if more {
				ds.notifyHistoryGC()
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		if busy {
			delay = min(2*delay, time.Second)
		} else if err != nil {
			delay = min(2*delay, time.Minute)
		}
	}
}

type historyPolicy struct {
	id    string
	limit int
}

func runningLimit(text string) (int, error) {
	var system *config.SystemConfig
	if strings.HasPrefix(strings.TrimSpace(text), "{") {
		var stored struct {
			System *config.SystemConfig `json:"system"`
		}
		if err := json.Unmarshal([]byte(text), &stored); err != nil {
			return 0, err
		}
		system = stored.System
	} else {
		cfg, err := config.NewParser(strings.NewReader(text)).Parse()
		if err != nil {
			return 0, err
		}
		system = cfg.System
	}
	if system == nil || system.ConfigurationDatabase == nil {
		return config.DefaultMaxConfigurations, nil
	}
	d := system.ConfigurationDatabase
	return d.MaxConfigurations, d.Validate()
}

// Raw datastore clients, restarts and rollbacks may have no validated
// snapshot. For large set configurations, reuse the parse of an unchanged
// body only after the complete text has passed the normal parser. Split
// only at independent, unquoted system statements. Never infer a default
// from a substring search, or skip parsing a changed or invalid body.
func (g *historyGC) resolveLimit(text string) (int, error) {
	if len(text) < 64<<10 || strings.HasPrefix(strings.TrimSpace(text), "{") {
		return runningLimit(text)
	}
	body := text
	for strings.HasPrefix(body, "set system host-name ") || strings.HasPrefix(body, "set system configuration-database ") {
		line, rest, ok := strings.Cut(body, "\n")
		if !ok || strings.ContainsAny(line, "\"#") {
			return runningLimit(text)
		}
		body = rest
	}
	if strings.Contains(body, "configuration-database") {
		return runningLimit(text)
	}
	sum := sha256.Sum256([]byte(body))
	if previous := g.bodyDigest.Load(); previous != nil && sum == *previous {
		return runningLimit(text[:len(text)-len(body)])
	}
	limit, err := runningLimit(text)
	if err == nil {
		g.bodyDigest.Store(&sum)
	}
	return limit, err
}

func (ds *sqliteDatastore) pruneHistoryBatch(ctx context.Context, db *sql.DB, policy *historyPolicy) (int, error) {
	g := ds.historyGC
	if g == nil || (g.override != nil && *g.override == 0) {
		return 0, nil
	}
	// Do not parse a tentative policy or compete for the writer lock
	// during confirmation. Recheck inside the transaction before deletion.
	if p, err := ds.pendingConfirmation(ctx, db); err != nil || p != nil {
		return 0, err
	}
	// Parse outside the writer transaction. History is immutable, so reuse
	// the parsed policy until the running UUID changes.
	known := g.policy.Load()
	var id string
	err := db.QueryRowContext(ctx, "SELECT commit_id FROM running_config WHERE id=1").Scan(&id)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if policy.id != id {
		var limit int
		if g.override != nil {
			limit = *g.override
		} else if known != nil && known.id == id {
			limit = known.limit
		} else {
			var text string
			if err := db.QueryRowContext(ctx, "SELECT config_text FROM commit_history WHERE commit_id=?", id).Scan(&text); err != nil {
				return 0, err
			}
			limit, err = g.resolveLimit(text)
			if err != nil {
				return 0, fmt.Errorf("invalid running retention policy")
			}
		}
		if policy.id != "" && config.RetentionReduced(policy.limit, limit) {
			slog.Warn("SQLite history retention reduced", "previous", policy.limit, "max_configurations", limit)
		}
		*policy = historyPolicy{id: id, limit: limit}
		// A newer commit can publish its policy while we parse the old one.
		// The transaction below still requires the same running UUID.
		g.policy.CompareAndSwap(known, &historyPolicy{id: id, limit: limit})
	}
	if policy.limit == 0 || !g.reservations.TryLock() {
		return 0, nil
	}
	defer g.reservations.Unlock()
	// Avoid contending for the writer unless there is work. This is only
	// a hint: the deletion boundary is calculated again inside BEGIN IMMEDIATE.
	var excess bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM commit_history ORDER BY seq DESC LIMIT 1 OFFSET ?)`, policy.limit).Scan(&excess); err != nil || !excess {
		return 0, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if p, err := ds.pendingConfirmation(ctx, tx); err != nil || p != nil {
		return 0, err
	}
	var current string
	if err := tx.QueryRowContext(ctx, `SELECT r.commit_id FROM running_config r
		JOIN commit_history h ON r.commit_id=h.commit_id
		WHERE r.id=1 AND h.seq=(SELECT max(seq) FROM commit_history)`).Scan(&current); err != nil {
		return 0, err
	}
	if current != id {
		ds.notifyHistoryGC()
		return 0, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT seq,config_size_bytes FROM commit_history
		WHERE seq < (SELECT seq FROM commit_history ORDER BY seq DESC LIMIT 1 OFFSET ?)
		ORDER BY seq LIMIT ?`, policy.limit-1, historyBatchRows)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()
	var last, total int64
	for rows.Next() {
		var seq, size int64
		if err := rows.Scan(&seq, &size); err != nil {
			return 0, err
		}
		if last != 0 && total+size > historyBatchBytes {
			break
		}
		last, total = seq, total+size
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	if err := rows.Err(); err != nil || last == 0 {
		return 0, err
	}
	result, err := tx.ExecContext(ctx, "DELETE FROM commit_history WHERE seq<=? AND commit_id<>?", last, id)
	if err != nil {
		return 0, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return int(count), nil
}
