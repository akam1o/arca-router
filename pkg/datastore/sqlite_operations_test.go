package datastore

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func requireStoreCode(t *testing.T, err error, want ErrorCode) {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) || e.Code != want {
		t.Fatalf("got %v, want %s", err, want)
	}
}

func TestSQLiteRevisionDiff(t *testing.T) {
	ctx := t.Context()
	ds := newV3TestStore(t)
	const original = "set system host-name edge\n"
	const extra = "set system domain-name example.org\n"
	_, err := ds.CompareCandidateRunning(ctx, "review")
	requireStoreCode(t, err, ErrCodeNotFound)
	if err := ds.SaveCandidate(ctx, "review", original); err != nil {
		t.Fatal(err)
	}
	first, err := ds.CompareCandidateRunning(ctx, "review")
	if err != nil || !first.HasChanges || first.DiffText != "+ "+original {
		t.Fatalf("first candidate: %+v, %v", first, err)
	}
	a := retentionCommit(t, ds, original, 0)
	for _, ending := range []string{"\n", "\r\n", "\r"} {
		if err := ds.SaveCandidate(ctx, "review", strings.TrimSuffix(original, "\n")+ending); err != nil {
			t.Fatal(err)
		}
		diff, err := ds.CompareCandidateRunning(ctx, "review")
		if err != nil || diff.HasChanges || diff.DiffText != "" {
			t.Fatalf("line ending %q: %+v, %v", ending, diff, err)
		}
	}
	b := retentionCommit(t, ds, original+extra, 0)
	for _, tc := range []struct{ from, to, want string }{
		{a, b, "[set] " + extra},
		{b, a, "[delete] " + extra},
	} {
		diff, err := ds.CompareCommits(ctx, tc.from, tc.to)
		if err != nil || !diff.HasChanges || FormatJunosStyleDiff(diff.DiffText) != "  "+original+tc.want {
			t.Fatalf("history diff: %+v, %v", diff, err)
		}
	}
	for _, pair := range [][2]string{{"missing", b}, {a, "missing"}} {
		_, err := ds.CompareCommits(ctx, pair[0], pair[1])
		requireStoreCode(t, err, ErrCodeNotFound)
	}
}

func TestSQLiteLegacyTimestampScan(t *testing.T) {
	var stamp sqliteUnixTime
	for _, raw := range []any{int(60), int32(60), int64(60), float64(60.5), []byte(" 60 "), time.Unix(60, 0),
		"1970-01-01 00:01", "1970-01-01T09:01:00.123+09:00", "1970-01-01 09:01:00 +0900 JST"} {
		if err := stamp.Scan(raw); err != nil || stamp.Unix() != 60 || stamp.Time().Location() != time.UTC {
			t.Errorf("timestamp %v: %v, %v", raw, stamp.Time(), err)
		}
	}
	for _, raw := range []any{nil, true, " ", "1970-02-30", []byte("broken")} {
		if err := stamp.Scan(raw); err == nil || stamp.Unix() != 60 {
			t.Errorf("bad timestamp %v: %v, %v", raw, stamp.Time(), err)
		}
	}
}

func TestSQLiteDeleteCandidateIsolation(t *testing.T) {
	ds := newV3TestStore(t)
	ctx := t.Context()
	if !ds.UsesRunningRetention() || !ds.ConfirmationSupported() {
		t.Fatal("missing persistent schema 3 capabilities")
	}
	for _, id := range []string{"a", "b"} {
		if err := ds.SaveCandidate(ctx, id, "set system host-name "+id); err != nil {
			t.Fatal(err)
		}
	}
	requireStoreCode(t, ds.DeleteCandidate(ctx, confirmationSlot), ErrCodeValidation)
	for range 2 {
		if err := ds.DeleteCandidate(ctx, "a"); err != nil {
			t.Fatal(err)
		}
	}
	_, err := ds.GetCandidate(ctx, "a")
	requireStoreCode(t, err, ErrCodeNotFound)
	if other, err := ds.GetCandidate(ctx, "b"); err != nil || other.ConfigText != "set system host-name b" {
		t.Fatalf("unrelated candidate: %+v, %v", other, err)
	}
}

func TestSQLiteLockOwnershipAndExpiry(t *testing.T) {
	ctx := t.Context()
	ds := newV3TestStore(t)
	const target = LockTargetCandidate
	requireStoreCode(t, ds.ExtendLock(ctx, "unknown", "one", 0), ErrCodeValidation)
	requireStoreCode(t, ds.StealLock(ctx, &StealLockRequest{Target: "unknown"}), ErrCodeValidation)
	requireStoreCode(t, ds.ExtendLock(ctx, target, "one", 0), ErrCodeNotFound)
	for _, name := range []string{target, LockTargetRunning} {
		if err := ds.AcquireLock(ctx, &LockRequest{Target: name, SessionID: "one", User: "alice", Timeout: time.Minute}); err != nil {
			t.Fatal(err)
		}
	}
	requireStoreCode(t, ds.ExtendLock(ctx, target, "two", time.Hour), ErrCodeConflict)
	start := time.Now().Truncate(time.Second)
	if err := ds.ExtendLock(ctx, target, "one", 0); err != nil {
		t.Fatal(err)
	}
	info, err := ds.GetLockInfo(ctx, target)
	if err != nil || info.ExpiresAt.Before(start.Add(30*time.Minute)) || info.ExpiresAt.After(time.Now().Add(30*time.Minute)) {
		t.Fatalf("default extension: %+v, %v", info, err)
	}
	req := &StealLockRequest{Target: target, NewSessionID: "two", User: "bob", Reason: "recovery"}
	if err := ds.StealLock(ctx, req); err != nil {
		t.Fatal(err)
	}
	requireStoreCode(t, ds.ExtendLock(ctx, target, "one", time.Hour), ErrCodeConflict)
	events, err := ds.ListAuditEvents(ctx, &AuditOptions{Action: "lock_steal", User: "bob", Result: "success"})
	if err != nil || len(events) != 1 || events[0].SessionID != "two" || !strings.Contains(events[0].Details, "session=one (user=alice), reason=recovery") {
		t.Fatalf("missing ownership trail: %+v, %v", events, err)
	}
	if _, err := ds.db.Exec(`UPDATE config_locks SET expires_at = 1 WHERE target = ?`, target); err != nil {
		t.Fatal(err)
	}
	requireStoreCode(t, ds.ExtendLock(ctx, target, "two", time.Hour), ErrCodeConflict)
	for range 2 {
		if err := ds.performLockCleanup(ctx); err != nil {
			t.Fatal(err)
		}
	}
	requireStoreCode(t, ds.ExtendLock(ctx, target, "two", time.Hour), ErrCodeNotFound)
	info, err = ds.GetLockInfo(ctx, LockTargetRunning)
	if err != nil || !info.IsLocked || info.SessionID != "one" {
		t.Fatalf("running lock changed: %+v, %v", info, err)
	}
	events, err = ds.ListAuditEvents(ctx, &AuditOptions{Action: "lock_cleanup"})
	if err != nil || len(events) != 1 || events[0].User != "system" {
		t.Fatalf("cleanup audit: %+v, %v", events, err)
	}
}

func TestSQLiteLockMutationRollsBackOnAuditFailure(t *testing.T) {
	ctx := t.Context()
	ds := newV3TestStore(t)
	const target = LockTargetCandidate
	if err := ds.AcquireLock(ctx, &LockRequest{Target: target, SessionID: "one", User: "alice"}); err != nil {
		t.Fatal(err)
	}
	before, err := ds.GetLockInfo(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ds.db.Exec(`CREATE TRIGGER fail_audit BEFORE INSERT ON audit_log
		BEGIN SELECT RAISE(ABORT, 'audit unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	requireStoreCode(t, ds.ExtendLock(ctx, target, "one", time.Hour), ErrCodeInternal)
	requireStoreCode(t, ds.StealLock(ctx, &StealLockRequest{Target: target, NewSessionID: "two", User: "bob"}), ErrCodeInternal)
	after, err := ds.GetLockInfo(ctx, target)
	if err != nil || *before != *after {
		t.Fatalf("unaudited lock change: %+v -> %+v, %v", before, after, err)
	}
}

func TestSQLiteAuditCleanupCutoff(t *testing.T) {
	ctx := t.Context()
	ds := newV3TestStore(t)
	cutoff := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, offset := range []time.Duration{-time.Second, 0, time.Second} {
		event := &AuditEvent{Timestamp: cutoff.Add(offset), Action: "commit", User: "alice", Result: "success"}
		if err := ds.LogAuditEvent(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []int64{1, 0} {
		if n, err := ds.CleanupAuditLog(ctx, cutoff); err != nil || n != want {
			t.Fatalf("deleted %d, want %d: %v", n, want, err)
		}
	}
	events, err := ds.ListAuditEvents(ctx, &AuditOptions{Action: "commit"})
	if err != nil || len(events) != 2 || !events[0].Timestamp.Equal(cutoff.Add(time.Second)) || !events[1].Timestamp.Equal(cutoff) {
		t.Fatalf("unexpected surviving audit records: %+v, %v", events, err)
	}
}
