package datastore

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
)

func TestSQLiteConfirmationLifecycle(t *testing.T) {
	t.Run("v2", func(t *testing.T) {
		testConfirmationLifecycle(t, openSQLiteDatastoreForTest(t, filepath.Join(t.TempDir(), "test.db")))
	})
	t.Run("v3", func(t *testing.T) {
		testConfirmationLifecycle(t, newV3TestStore(t))
	})
}

func testConfirmationLifecycle(t *testing.T, ds *sqliteDatastore) {
	ctx := t.Context()
	lock := &LockRequest{Target: LockTargetCandidate, SessionID: "owner", User: "alice"}
	save := func(name string, minutes uint32) string {
		t.Helper()
		if err := ds.AcquireLock(ctx, lock); err != nil {
			t.Fatal(err)
		}
		if err := ds.SaveCandidate(ctx, "owner", "set system host-name "+name); err != nil {
			t.Fatal(err)
		}
		id, err := ds.Commit(ctx, &CommitRequest{SessionID: "owner", User: "alice", ConfirmMinutes: minutes})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	base := save("base", 0)
	trial := save("trial", 1)
	if ds.v3 {
		p, err := ds.PendingConfirmation(ctx)
		if err != nil || p == nil {
			t.Fatalf("missing pending commit: %v", err)
		}
		for _, id := range []string{base, trial} {
			if _, err := ds.db.Exec(`DELETE FROM commit_history WHERE commit_id=?`, id); err == nil {
				t.Fatal("deleted protected revision")
			}
		}
		ds = reopenV3TestStore(t, ds)
		restored, err := ds.PendingConfirmation(ctx)
		if err != nil || restored == nil || *restored != *p {
			t.Fatalf("pending state changed on reopen: %v", err)
		}
	}
	if err := ds.CleanupEphemeralState(ctx); err != nil {
		t.Fatal(err)
	}
	p, err := ds.PendingConfirmation(ctx)
	if err != nil || p == nil || p.CommitID != trial || p.PreviousID != base {
		t.Fatalf("lost deadline: %v %v", p, err)
	}
	if ds.AcquireLock(ctx, lock) == nil || ds.DeleteCandidate(ctx, confirmationSlot) == nil || ds.SaveCandidate(ctx, confirmationSlot, "") == nil {
		t.Fatal("pending state not protected")
	}
	if ds.Confirm(ctx, base, "alice") == nil || ds.Expire(ctx, *p) == nil {
		t.Fatal("wrong ID or early rollback accepted")
	}
	if err := ds.Confirm(ctx, trial, "alice"); err != nil {
		t.Fatal(err)
	}
	confirmed, version, err := ds.GetRunningWithVersion(ctx)
	if err != nil || version != 2 || confirmed.CommitID != trial {
		t.Fatalf("confirm changed the running revision: version=%d err=%v", version, err)
	}
	if ds.Confirm(ctx, trial, "alice") == nil {
		t.Fatal("confirmed twice")
	}
	id := save("temporary", 1)
	p, err = ds.PendingConfirmation(ctx)
	if err != nil || p == nil || p.CommitID != id || p.PreviousID != trial {
		t.Fatalf("wrong pending state: %v %v", p, err)
	}
	p.Deadline = time.Now().Add(-time.Second)
	if ds.v3 {
		mustExec(t, ds.db, `UPDATE pending_confirmation SET deadline_ns=?`, p.Deadline.UnixNano())
	} else {
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, ds.db, "UPDATE candidate_configs SET config_text=? WHERE session_id=?", string(raw), confirmationSlot)
	}
	if ds.Confirm(ctx, id, "alice") == nil {
		t.Fatal("late confirmation succeeded")
	}
	bad := *p
	bad.PreviousID = base
	if ds.Expire(ctx, bad) == nil {
		t.Fatal("wrong target accepted")
	}
	if err := ds.Expire(ctx, *p); err != nil {
		t.Fatal(err)
	}
	if ds.Expire(ctx, *p) == nil {
		t.Fatal("expired twice")
	}
	current, version, err := ds.GetRunningWithVersion(ctx)
	if err != nil || version != 4 || current.ConfigText != "set system host-name trial" {
		t.Fatalf("timeout rollback: version=%d err=%v", version, err)
	}
	history, err := ds.GetCommit(ctx, current.CommitID)
	if err != nil || !history.IsRollback {
		t.Fatal("rollback history missing")
	}
	if err := ds.AcquireLock(ctx, lock); err != nil {
		t.Fatal(err)
	}
}

func TestFailedCommitDoesNotLeaveConfirmation(t *testing.T) {
	t.Run("v2", func(t *testing.T) {
		testFailedConfirmation(t, openSQLiteDatastoreForTest(t, filepath.Join(t.TempDir(), "test.db")))
	})
	t.Run("v3", func(t *testing.T) {
		testFailedConfirmation(t, newV3TestStore(t))
	})
}

func testFailedConfirmation(t *testing.T, ds *sqliteDatastore) {
	ctx := t.Context()
	if err := ds.AcquireLock(ctx, &LockRequest{Target: LockTargetCandidate, SessionID: "s", User: "alice"}); err != nil {
		t.Fatal(err)
	}
	if err := ds.SaveCandidate(ctx, "s", "set system host-name base"); err != nil {
		t.Fatal(err)
	}
	req := &CommitRequest{User: "alice", SessionID: "s", ConfirmMinutes: 1}
	if _, err := ds.Commit(ctx, req); err == nil {
		t.Fatal("accepted missing baseline")
	}
	req.ConfirmMinutes = 0
	if _, err := ds.Commit(ctx, req); err != nil {
		t.Fatal(err)
	}
	req.ConfirmMinutes = 1
	if _, err := ds.Commit(ctx, req); err == nil {
		t.Fatal("accepted missing lock")
	}
	if p, err := ds.PendingConfirmation(ctx); err != nil || p != nil {
		t.Fatal("orphan confirmation", err)
	}
}
