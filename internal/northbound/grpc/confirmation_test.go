package grpc

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	apiv1 "github.com/akam1o/arca-router/api/v1"
	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/internal/store/sqlite"
	"github.com/akam1o/arca-router/pkg/config"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestConfirmationGuards(t *testing.T) {
	ctx := t.Context()
	parse := func(text string) (*model.RouterConfig, error) {
		cfg, err := config.NewParser(strings.NewReader(text)).Parse()
		if err != nil {
			return nil, err
		}
		return model.FromLegacyConfig(cfg), nil
	}
	dbPath := filepath.Join(t.TempDir(), "router.db")
	st, err := sqlite.NewFromPath(dbPath, sqlite.WithLegacyTextParser(parse))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	base, err := parse("set system host-name baseline")
	if err != nil {
		t.Fatal(err)
	}
	baseID, err := st.SaveCommit(ctx, model.NewSnapshot(base, 1, "test", "base"))
	if err != nil {
		t.Fatal(err)
	}
	eng := engine.NewEngine(nil, testLogger())
	eng.InitializeRunning(base, 1)
	s := NewServer(eng, st, testLogger())
	s.SetConfigTextParser(parse)
	t.Cleanup(s.Stop)
	api := configServiceAdapter{server: s}
	session, err := s.CreateSession(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AcquireLock(ctx, session, "alice"); err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceCandidate(ctx, session, "set system host-name temporary"); err != nil {
		t.Fatal(err)
	}
	r := &apiv1.CommitConfirmedRequest{SessionId: session, Minutes: 1}
	result, err := api.CommitConfirmed(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.CommitConfirmed(ctx, r); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("nested commit: %v", err)
	}
	if _, _, err := s.Commit(ctx, session, "alice", "another"); err == nil {
		t.Fatal("ordinary commit allowed")
	}
	if _, _, err := s.Rollback(ctx, session, baseID, "alice", ""); err == nil {
		t.Fatal("manual rollback allowed")
	}
	confirm := &apiv1.ConfirmCommitRequest{SessionId: session, CommitId: baseID}
	if _, err := api.ConfirmCommit(ctx, confirm); err == nil {
		t.Fatal("wrong ID accepted")
	}
	confirm.CommitId = result.CommitId
	if err := s.ReplaceCandidate(ctx, session, "set system host-name edited"); err != nil {
		t.Fatal(err)
	}
	if _, err := api.ConfirmCommit(ctx, confirm); err == nil {
		t.Fatal("confirmed while editing")
	}
	if err := s.Discard(ctx, session); err != nil {
		t.Fatal(err)
	}
	if _, err := api.ConfirmCommit(ctx, confirm); err != nil {
		t.Fatal(err)
	}
	if _, err := api.ConfirmCommit(ctx, confirm); err == nil {
		t.Fatal("confirmed twice")
	}
	if eng.Running().System.HostName != "temporary" {
		t.Fatal("changed running config on confirm")
	}

	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	exec := func(query string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	expire := func() {
		t.Helper()
		if err := s.ReplaceCandidate(ctx, session, "set system host-name transient"); err != nil {
			t.Fatal(err)
		}
		if _, err := api.CommitConfirmed(ctx, r); err != nil {
			t.Fatal(err)
		}
		exec(`UPDATE candidate_configs SET config_text=json_set(config_text,'$.Deadline','2000-01-01T00:00:00Z')`)
	}
	exec(`CREATE TRIGGER fail_rollback BEFORE INSERT ON commit_history WHEN NEW.is_rollback=1
	      BEGIN SELECT RAISE(ABORT, 'simulated write failure'); END`)
	expire()
	waitFor := func(done func() bool) {
		t.Helper()
		end := time.Now().Add(5 * time.Second)
		for !done() {
			if time.Now().After(end) {
				t.Fatal("timeout waiting for rollback")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitFor(func() bool { return eng.Running().System.HostName == "temporary" })
	if p, err := st.Confirmations().PendingConfirmation(ctx); err != nil || p == nil {
		t.Fatal("lost pending rollback after persistence failure", err)
	}
	exec("DROP TRIGGER fail_rollback")
	waitFor(func() bool {
		p, err := st.Confirmations().PendingConfirmation(ctx)
		return err == nil && p == nil
	})
	if err := s.Discard(ctx, session); err != nil {
		t.Fatal(err)
	}
	// Stop the timer before simulating downtime across the next deadline.
	if err := s.ReplaceCandidate(ctx, session, "set system host-name transient"); err != nil {
		t.Fatal(err)
	}
	if _, err := api.CommitConfirmed(ctx, r); err != nil {
		t.Fatal(err)
	}
	s.Stop()
	exec(`UPDATE candidate_configs SET config_text=json_set(config_text,'$.Deadline','2000-01-01T00:00:00Z')`)
	if err := st.CleanupEphemeralState(ctx); err != nil {
		t.Fatal(err)
	}
	if snap, err := st.GetLatestSnapshot(ctx); err != nil || snap.Config.System.HostName != "temporary" {
		t.Fatal("expired configuration survived startup cleanup", err)
	}
}

func TestCommitConfirmedRequiresSupport(t *testing.T) {
	api := configServiceAdapter{server: NewServer(engine.NewEngine(nil, testLogger()), &fakeStore{}, testLogger())}
	for minutes, want := range map[uint32]codes.Code{0: codes.InvalidArgument, 65536: codes.InvalidArgument, 10: codes.FailedPrecondition} {
		if _, err := api.CommitConfirmed(t.Context(), &apiv1.CommitConfirmedRequest{Minutes: minutes}); status.Code(err) != want {
			t.Fatalf("%d: %v", minutes, err)
		}
	}
}
