package datastore

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	pb "go.etcd.io/etcd/api/v3/etcdserverpb"
	clientv3 "go.etcd.io/etcd/client/v3"
)

// Model only the equality guards and writes used by lock and commit operations.
// Lease TTLs are explicit inputs; no background timers or automatic key expiry.
type conditionalKV struct {
	*fixtureKV
	clientv3.Lease
	next           clientv3.LeaseID
	ttl            map[clientv3.LeaseID]int64
	beforeCommit   func()
	changedKey     string
	txnErr, ttlErr error
}

func transactionStore() (*etcdDatastore, *conditionalKV) {
	ds, base := newFixtureEtcd()
	kv := &conditionalKV{fixtureKV: base, ttl: make(map[clientv3.LeaseID]int64)}
	ds.client.KV, ds.client.Lease = kv, kv
	return ds, kv
}

func (kv *conditionalKV) Grant(_ context.Context, ttl int64) (*clientv3.LeaseGrantResponse, error) {
	kv.next++
	kv.ttl[kv.next] = ttl
	return &clientv3.LeaseGrantResponse{ID: kv.next, TTL: ttl}, nil
}

func (kv *conditionalKV) Revoke(_ context.Context, id clientv3.LeaseID) (*clientv3.LeaseRevokeResponse, error) {
	delete(kv.ttl, id)
	return &clientv3.LeaseRevokeResponse{}, nil
}

func (kv *conditionalKV) TimeToLive(_ context.Context, id clientv3.LeaseID, _ ...clientv3.LeaseOption) (*clientv3.LeaseTimeToLiveResponse, error) {
	return &clientv3.LeaseTimeToLiveResponse{ID: id, TTL: kv.ttl[id]}, kv.ttlErr
}

type conditionalTxn struct {
	kv     *conditionalKV
	guards []clientv3.Cmp
	writes []clientv3.Op
}

func (kv *conditionalKV) Txn(context.Context) clientv3.Txn        { return &conditionalTxn{kv: kv} }
func (tx *conditionalTxn) If(guards ...clientv3.Cmp) clientv3.Txn { tx.guards = guards; return tx }
func (tx *conditionalTxn) Then(ops ...clientv3.Op) clientv3.Txn   { tx.writes = ops; return tx }
func (tx *conditionalTxn) Else(ops ...clientv3.Op) clientv3.Txn {
	// Ignore the optional diagnostic read on lock contention.
	if len(ops) != 1 || !ops[0].IsGet() {
		panic("unexpected failure branch")
	}
	return tx
}

func (tx *conditionalTxn) Commit() (*clientv3.TxnResponse, error) {
	kv := tx.kv
	if kv.txnErr != nil {
		return nil, kv.txnErr
	}
	if kv.beforeCommit != nil {
		hook := kv.beforeCommit
		kv.beforeCommit = nil
		hook()
	}
	for _, guard := range tx.guards {
		cmp := pb.Compare(guard)
		value, exists := kv.data[string(cmp.Key)]
		if cmp.Result != pb.Compare_EQUAL {
			panic("unexpected comparison")
		}
		switch cmp.Target {
		case pb.Compare_VALUE:
			if !exists || value != string(cmp.GetValue()) {
				return &clientv3.TxnResponse{}, nil
			}
		case pb.Compare_MOD:
			var rev int64
			if string(cmp.Key) == kv.changedKey {
				rev = 8
			} else if exists {
				rev = 7
			} // fixtureKV.Get reports revision 7 for existing keys.
			if rev != cmp.GetModRevision() {
				return &clientv3.TxnResponse{}, nil
			}
		default:
			panic("unexpected comparison target")
		}
	}
	for _, op := range tx.writes {
		key := string(op.KeyBytes())
		switch {
		case op.IsDelete():
			delete(kv.data, key)
		case op.IsPut():
			kv.data[key] = string(op.ValueBytes())
		default:
			panic("unexpected write")
		}
	}
	return &clientv3.TxnResponse{Succeeded: true}, nil
}

func TestEtcdLeaseOwnership(t *testing.T) {
	ctx := t.Context()
	ds, kv := transactionStore()
	const target = LockTargetCandidate
	owner := &LockRequest{Target: target, SessionID: "a", User: "alice"}
	other := &LockRequest{Target: target, SessionID: "b", User: "bob"}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	requireStoreCode(t, ds.ExtendLock(ctx, target, "a", 0), ErrCodeNotFound)
	must(ds.AcquireLock(ctx, owner))
	first := kv.next
	if kv.ttl[first] != 1800 {
		t.Fatal(kv.ttl)
	}
	for _, err := range []error{
		ds.AcquireLock(ctx, other), ds.ReleaseLock(ctx, target, "b"),
		ds.ExtendLock(ctx, target, "b", 0),
		ds.StealLock(ctx, &StealLockRequest{Target: target, TargetSessionID: "stale", NewSessionID: "b"}),
	} {
		requireStoreCode(t, err, ErrCodeConflict)
	}
	if len(kv.ttl) != 1 || kv.ttl[first] != 1800 {
		t.Fatal("contention leaked or revoked lease", kv.ttl)
	}
	owner.Timeout = 45 * time.Second
	must(ds.AcquireLock(ctx, owner))
	if len(kv.ttl) != 1 || kv.ttl[kv.next] != 45 || kv.next == first {
		t.Fatal("lease not replaced", kv.ttl)
	}
	must(ds.StealLock(ctx, &StealLockRequest{Target: target, TargetSessionID: "a", NewSessionID: "b", User: "bob", Reason: "maintenance"}))
	requireStoreCode(t, ds.ReleaseLock(ctx, target, "a"), ErrCodeConflict)
	info, err := ds.GetLockInfo(ctx, target)
	must(err)
	if !info.IsLocked || info.SessionID != "b" || len(kv.ttl) != 1 {
		t.Fatalf("handoff: %+v %v", info, kv.ttl)
	}
	must(ds.ReleaseLock(ctx, target, "b"))
	must(ds.ReleaseLock(ctx, target, "b"))
	if len(kv.ttl) != 0 {
		t.Fatal(kv.ttl)
	}
	events, err := ds.ListAuditEvents(ctx, &AuditOptions{Action: "lock_steal"})
	must(err)
	if len(events) != 1 || events[0].SessionID != "b" || events[0].Result != "success" {
		t.Fatal(events)
	}
}

func TestEtcdConditionalLockChanges(t *testing.T) {
	ctx := t.Context()
	const target = LockTargetCandidate
	for _, action := range []string{"acquire", "extend", "release", "steal"} {
		t.Run(action, func(t *testing.T) {
			ds, kv := transactionStore()
			req := &LockRequest{Target: target, SessionID: "a", User: "alice"}
			if action != "acquire" {
				if err := ds.AcquireLock(ctx, req); err != nil {
					t.Fatal(err)
				}
			}
			leases := maps.Clone(kv.ttl)
			const winner = `{"session_id":"winner","user":"bob"}`
			key := ds.lockKeyForTarget(target)
			kv.beforeCommit = func() { kv.data[key] = winner }
			var err error
			switch action {
			case "acquire":
				err = ds.AcquireLock(ctx, req)
			case "extend":
				err = ds.ExtendLock(ctx, target, "a", 0)
			case "release":
				err = ds.ReleaseLock(ctx, target, "a")
			case "steal":
				err = ds.StealLock(ctx, &StealLockRequest{Target: target, NewSessionID: "b", TargetSessionID: "a"})
			}
			requireStoreCode(t, err, ErrCodeConflict)
			if kv.data[key] != winner || !maps.Equal(leases, kv.ttl) {
				t.Fatal("lost concurrent lock or leaked lease")
			}
		})
	}
}

func TestEtcdCommitRollbackTransactions(t *testing.T) {
	ds, kv := transactionStore()
	ctx := t.Context()
	lock := &LockRequest{Target: LockTargetCandidate, SessionID: "a", User: "alice"}
	req := &CommitRequest{SessionID: "a", User: "alice", KeepLock: true, CorrelationID: "edit"}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const original = "set system host-name first\n"
	must(ds.SaveCandidate(ctx, "a", original))
	_, err := ds.Commit(ctx, req)
	requireStoreCode(t, err, ErrCodeConflict)
	must(ds.AcquireLock(ctx, lock))
	first, err := ds.Commit(ctx, req)
	must(err)
	if first == "" || len(kv.ttl) != 1 {
		t.Fatal("commit did not retain lock")
	}
	_, err = ds.GetCandidate(ctx, "a")
	requireStoreCode(t, err, ErrCodeNotFound)
	must(ds.SaveCandidate(ctx, "a", "set system host-name second\n"))
	req.KeepLock = false
	second, err := ds.Commit(ctx, req)
	must(err)
	if second == first || len(kv.ttl) != 0 {
		t.Fatal("second commit did not release lease")
	}
	restore := &RollbackRequest{SessionID: "a", User: "alice", CommitID: first, CorrelationID: "restore"}
	_, err = ds.Rollback(ctx, restore)
	requireStoreCode(t, err, ErrCodeConflict)
	must(ds.AcquireLock(ctx, lock))
	restored, err := ds.Rollback(ctx, restore)
	must(err)
	running, err := ds.GetRunning(ctx)
	must(err)
	if running.CommitID != restored || running.ConfigText != original || restored == first || len(kv.ttl) != 0 {
		t.Fatalf("rollback: %+v", running)
	}
	history, err := ds.ListCommitHistory(ctx, nil)
	must(err)
	if len(history) != 3 || history[0].CommitID != restored || !history[0].IsRollback || history[1].CommitID != second {
		t.Fatalf("history: %+v", history)
	}
	events, err := ds.ListAuditEvents(ctx, &AuditOptions{Action: "rollback"})
	must(err)
	if len(events) != 1 || events[0].CorrelationID != "restore" {
		t.Fatalf("audit: %+v", events)
	}
}

func TestEtcdRejectedWritesPreserveState(t *testing.T) {
	for _, action := range []string{"commit", "rollback"} {
		for _, fault := range []string{"owner changed", "expired", "unverifiable", "transaction error", "candidate deleted", "candidate rewritten"} {
			if action == "rollback" && (fault == "candidate deleted" || fault == "candidate rewritten") {
				continue
			}
			t.Run(action+"/"+fault, func(t *testing.T) {
				ctx := t.Context()
				ds, kv := transactionStore()
				if err := ds.AcquireLock(ctx, &LockRequest{Target: LockTargetCandidate, SessionID: "a", User: "alice"}); err != nil {
					t.Fatal(err)
				}
				if err := ds.SaveCandidate(ctx, "a", "set system host-name new"); err != nil {
					t.Fatal(err)
				}
				kv.data["/test/commits/old"] = `{"commit_id":"old","config_text":"set system host-name old"}`
				kv.data["/test/running/config"] = "set system host-name active"
				want := maps.Clone(kv.data)
				code := ErrCodeConflict
				switch fault {
				case "owner changed":
					want["/test/lock/candidate"] = `{"session_id":"b"}`
					kv.beforeCommit = func() { kv.data["/test/lock/candidate"] = `{"session_id":"b"}` }
				case "candidate deleted":
					delete(want, "/test/candidates/a")
					kv.beforeCommit = func() { delete(kv.data, "/test/candidates/a") }
				case "candidate rewritten":
					// Same value, different revision: a value-only check would miss this.
					kv.beforeCommit = func() { kv.changedKey = "/test/candidates/a" }
				case "expired":
					kv.ttl[kv.next] = 0
				case "unverifiable":
					kv.ttlErr = errors.New("lease unavailable")
				case "transaction error":
					kv.txnErr = errors.New("write rejected")
					code = ErrCodeInternal
				}
				var id string
				var err error
				if action == "commit" {
					id, err = ds.Commit(ctx, &CommitRequest{SessionID: "a", User: "alice"})
				} else {
					id, err = ds.Rollback(ctx, &RollbackRequest{SessionID: "a", User: "alice", CommitID: "old"})
				}
				requireStoreCode(t, err, code)
				if id != "" || !maps.Equal(kv.data, want) || len(kv.ttl) != 1 {
					t.Fatal("rejected write changed state")
				}
			})
		}
	}
}
