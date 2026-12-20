package sqlite

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/akam1o/arca-router/internal/model"
	pkgconfig "github.com/akam1o/arca-router/pkg/config"
	"github.com/akam1o/arca-router/pkg/datastore"
)

// The larger profiles are opt-in: each uses a fresh on-disk database and
// the largest can write several GiB. Never accept a production DB path.
func TestSQLiteStorageBaseline(t *testing.T) {
	profiles := []struct{ bytes, commits int }{{4096, 3}}
	if os.Getenv("ARCA_SQLITE_BASELINE") == "1" {
		profiles = []struct{ bytes, commits int }{
			{100 << 10, 1000}, {1 << 20, 1000}, {10 << 20, 100},
		}
	}
	for _, p := range profiles {
		t.Run(fmt.Sprintf("%dKiB-%d", p.bytes>>10, p.commits), func(t *testing.T) {
			runSQLiteBaseline(t, p.bytes, p.commits)
		})
	}
}

func runSQLiteBaseline(t *testing.T, size, n int) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "config.db")
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	var parseTime time.Duration
	parser := WithLegacyTextParser(func(text string) (*model.RouterConfig, error) {
		start := time.Now()
		cfg, err := pkgconfig.NewParser(strings.NewReader(text)).Parse()
		parseTime = time.Since(start)
		if err != nil {
			return nil, err
		}
		return model.FromLegacyConfig(cfg), nil
	})
	open := func() *Store {
		t.Helper()
		s, err := NewFromPath(path, parser)
		check(err)
		t.Cleanup(func() { check(s.Close()) })
		return s
	}
	s := open()
	lock := &datastore.LockRequest{Target: datastore.LockTargetCandidate, SessionID: "baseline", User: "lab", Timeout: time.Minute}
	req := &datastore.CommitRequest{SessionID: lock.SessionID, User: lock.User}
	// Fixed-width hostnames make every generation distinct without changing
	// its byte count. Only the final partial line is padded.
	host := func(i int) string { return fmt.Sprintf("lab-%06d", i) }
	header := func(i int) string { return "set system host-name " + host(i) + "\n" }
	var body strings.Builder
	routes := 0
	for i := 0; ; i++ {
		line := fmt.Sprintf("set routing-options static route 10.%d.%d.%d/32 next-hop 192.0.2.2\n", i>>16, i>>8&255, i&255)
		remaining := size - len(header(0)) - body.Len()
		if len(line) > remaining {
			body.WriteString(strings.Repeat(" ", remaining))
			break
		}
		body.WriteString(line)
		routes++
	}
	text := func(i int) string { return header(i) + body.String() }
	fileSize := func(name string) int64 {
		info, err := os.Stat(name)
		check(err)
		return info.Size()
	}
	var last, previous string
	commit, total := make([]time.Duration, n), make([]time.Duration, n)
	var peakWAL int64
	for i := range n {
		candidate := text(i + 1)
		start := time.Now()
		check(s.ds.AcquireLock(ctx, lock))
		check(s.ds.SaveCandidate(ctx, req.SessionID, candidate))
		begin := time.Now()
		id, err := s.ds.Commit(ctx, req)
		end := time.Now()
		check(err)
		commit[i], total[i] = end.Sub(begin), end.Sub(start)
		previous, last = last, id
		peakWAL = max(peakWAL, fileSize(path+"-wal"))
		if i+1 == 100 || i+1 == n {
			t.Logf("commits=%d db_bytes=%d wal_bytes=%d", i+1, fileSize(path), fileSize(path+"-wal"))
		}
	}
	for name, samples := range map[string][]time.Duration{"commit": commit, "lock_save_commit": total} {
		slices.Sort(samples)
		ms := func(p int) float64 { return float64(samples[(p*n+99)/100-1]) / float64(time.Millisecond) }
		t.Logf("%s_ms p50=%.3f p95=%.3f p99=%.3f", name, ms(50), ms(95), ms(99))
	}
	check(s.Close())
	closed := fileSize(path)
	db, err := sql.Open("sqlite3", "file:"+path+"?mode=ro")
	check(err)
	defer db.Close()
	var schema, history int
	var journal, version string
	check(db.QueryRow("SELECT sqlite_version()").Scan(&version))
	check(db.QueryRow("SELECT MAX(version) FROM schema_version").Scan(&schema))
	check(db.QueryRow("PRAGMA journal_mode").Scan(&journal))
	check(db.QueryRow("SELECT count(*) FROM commit_history").Scan(&history))
	if schema == 2 {
		var matches, running int
		check(db.QueryRow(`SELECT count(*) FROM running_config`).Scan(&running))
		check(db.QueryRow(`SELECT count(*) FROM running_config r JOIN commit_history h USING(commit_id)
			WHERE r.config_text=h.config_text AND length(CAST(h.config_text AS BLOB))=?`, size).Scan(&matches))
		if running != n || history != n || matches != n {
			t.Fatalf("running=%d history=%d matching=%d want %d", running, history, matches, n)
		}
	}
	check(db.Close())
	t.Logf("sqlite=%s schema=%d journal=%s history=%d closed_db_bytes=%d max_sampled_wal_bytes=%d",
		version, schema, journal, history, closed, peakWAL)
	reopen := func(id string, generation, wantVersion int) {
		t.Helper()
		start := time.Now()
		s = open()
		check(s.CleanupEphemeralState(ctx))
		parseTime = 0
		snap, err := s.GetLatestSnapshot(ctx)
		elapsed := time.Since(start)
		check(err)
		if snap == nil || snap.Version != uint64(wantVersion) || snap.Config == nil ||
			snap.Config.System == nil || snap.Config.System.HostName != host(generation) ||
			snap.Config.Routing == nil || len(snap.Config.Routing.StaticRoutes) != routes {
			t.Fatalf("unexpected snapshot after reopen, want generation %d version %d", generation, wantVersion)
		}
		readStart := time.Now()
		running, err := s.ds.GetRunning(ctx)
		readTime := time.Since(readStart)
		check(err)
		if running.CommitID != id || running.ConfigText != text(generation) {
			t.Fatal("running ID or text changed across reopen")
		}
		t.Logf("reopen_and_load_ms=%.3f parse_ms=%.3f warm_get_running_ms=%.3f routes=%d version=%d",
			elapsed.Seconds()*1000, parseTime.Seconds()*1000, readTime.Seconds()*1000, routes, snap.Version)
	}
	reopen(last, n, n)
	check(s.ds.AcquireLock(ctx, lock))
	start := time.Now()
	id, err := s.ds.Rollback(ctx, &datastore.RollbackRequest{SessionID: lock.SessionID, User: lock.User, CommitID: previous})
	elapsed := time.Since(start)
	check(err)
	entry, err := s.ds.GetCommit(ctx, id)
	check(err)
	if !entry.IsRollback || id == previous || id == last {
		t.Fatal("rollback did not create a new revision")
	}
	t.Logf("rollback_ms=%.3f", elapsed.Seconds()*1000)
	check(s.Close())
	reopen(id, n-1, n+1)
}
