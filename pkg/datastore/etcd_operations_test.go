package datastore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"go.etcd.io/etcd/api/v3/etcdserverpb"
	"go.etcd.io/etcd/api/v3/mvccpb"
	clientv3 "go.etcd.io/etcd/client/v3"
)

// Only the KV operations used by the read paths, candidates and audit log.
// Transaction tests extend this with conditional writes and lease responses.
type fixtureKV struct {
	clientv3.KV
	data      map[string]string
	configRev int64
}

func newFixtureEtcd() (*etcdDatastore, *fixtureKV) {
	kv := &fixtureKV{data: map[string]string{}}
	return &etcdDatastore{client: &clientv3.Client{KV: kv}, prefix: "/test/", timeout: time.Second}, kv
}

func (kv *fixtureKV) Get(ctx context.Context, key string, opts ...clientv3.OpOption) (*clientv3.GetResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	op := clientv3.OpGet(key, opts...)
	if key == "/test/running/config" {
		kv.configRev = op.Rev()
	}
	resp := &clientv3.GetResponse{Header: &etcdserverpb.ResponseHeader{Revision: 42}}
	end := string(op.RangeBytes())
	for _, k := range slices.Sorted(maps.Keys(kv.data)) {
		if end == "" && k != key || end != "" && (k < key || k >= end) {
			continue
		}
		if op.Limit() > 0 && int64(len(resp.Kvs)) == op.Limit() {
			resp.More = true
			break
		}
		resp.Kvs = append(resp.Kvs, &mvccpb.KeyValue{Key: []byte(k), Value: []byte(kv.data[k]), ModRevision: 7})
	}
	return resp, nil
}

func (kv *fixtureKV) Put(_ context.Context, key, value string, _ ...clientv3.OpOption) (*clientv3.PutResponse, error) {
	kv.data[key] = value
	return &clientv3.PutResponse{}, nil
}

func (kv *fixtureKV) Delete(_ context.Context, key string, _ ...clientv3.OpOption) (*clientv3.DeleteResponse, error) {
	delete(kv.data, key)
	return &clientv3.DeleteResponse{}, nil
}

func TestEtcdCandidateAndRevisionConsistency(t *testing.T) {
	ds, kv := newFixtureEtcd()
	ctx := t.Context()
	const text = "set system host-name edge\n"
	_, err := ds.CompareCandidateRunning(ctx, "a")
	requireStoreCode(t, err, ErrCodeNotFound)
	if err := ds.SaveCandidate(ctx, "a", text); err != nil {
		t.Fatal(err)
	}
	diff, err := ds.CompareCandidateRunning(ctx, "a")
	if err != nil || diff.DiffText != "+ "+text {
		t.Fatalf("initial candidate: %+v, %v", diff, err)
	}
	kv.data["/test/running/current"] = `{"commit_id":"first","timestamp":"2026-01-01T00:00:00Z"}`
	_, err = ds.CompareCandidateRunning(ctx, "a")
	requireStoreCode(t, err, ErrCodeInternal)
	kv.data["/test/running/config"] = text
	diff, err = ds.CompareCandidateRunning(ctx, "a")
	if err != nil || diff.HasChanges || kv.configRev != 42 {
		t.Fatalf("running read at revision %d: %+v, %v", kv.configRev, diff, err)
	}
	status, err := ds.EtcdStatus(ctx)
	if err != nil || status.Revision != 42 || status.RunningRevision != 7 || status.RunningCommitID != "first" {
		t.Fatalf("metadata: %+v, %v", status, err)
	}
	kv.data["/test/candidates/a"] = `{"session_id":"a","created_at":"2025-01-01T00:00:00Z"}`
	if err := ds.SaveCandidate(ctx, "a", text); err != nil {
		t.Fatal(err)
	}
	candidate, err := ds.GetCandidate(ctx, "a")
	if err != nil || candidate.CreatedAt.Year() != 2025 || candidate.SessionID != "a" || candidate.ConfigText != text {
		t.Fatalf("updated candidate: %+v, %v", candidate, err)
	}
	for range 2 {
		if err := ds.DeleteCandidate(ctx, "a"); err != nil {
			t.Fatal(err)
		}
	}
	_, err = ds.GetCandidate(ctx, "a")
	requireStoreCode(t, err, ErrCodeNotFound)
}

func TestEtcdIndexedHistoryAcrossPages(t *testing.T) {
	ds, kv := transactionStore()
	ctx := t.Context()
	base := time.Unix(1700000000, 0).UTC()
	for i := 0; i < commitHistoryIndexPageSize+2; i++ {
		id := fmt.Sprintf("commit-%04d", i)
		entry := commitEntry{CommitID: id, Timestamp: base.Add(time.Duration(i) * time.Second), ConfigText: id, User: "alice"}
		data, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		kv.data["/test/commits/"+id] = string(data)
	}
	for _, indexed := range []bool{false, true} {
		if indexed {
			const version = "/test/metadata/commit-history-index-version"
			kv.data["/test/commits/malformed"] = "{"
			kv.data["/test/commits/empty"] = "{}"
			// Fail after the first full batch, then retry from the legacy records.
			kv.beforeCommit = func() { kv.txnErr = errors.New("interrupted backfill") }
			err := ds.ensureCommitHistoryIndex(ctx)
			requireStoreCode(t, err, ErrCodeInternal)
			if !errors.Is(err, kv.txnErr) || kv.data[version] != "" {
				t.Fatal("backfill masked failure or marked a partial index complete")
			}
			kv.txnErr = nil
			if err := ds.ensureCommitHistoryIndex(ctx); err != nil || kv.data[version] != commitHistoryIndexVersion {
				t.Fatalf("index recovery: %v", err)
			}
			if got, want := len(kv.data), 2*(commitHistoryIndexPageSize+2)+3; got != want {
				t.Fatalf("after recovery got %d keys, want %d", got, want)
			}
			kv.txnErr = errors.New("current index must not trigger writes")
			if err := ds.ensureCommitHistoryIndex(ctx); err != nil {
				t.Fatal(err)
			}
		}
		page, err := ds.ListCommitHistory(ctx, &HistoryOptions{Offset: commitHistoryIndexPageSize - 1, Limit: 2})
		if err != nil || len(page) != 2 || page[0].CommitID != "commit-0002" || page[1].CommitID != "commit-0001" {
			t.Fatalf("indexed=%t: page boundary %+v, %v", indexed, page, err)
		}
	}
	diff, err := ds.CompareCommits(ctx, "commit-0001", "commit-0002")
	if err != nil || !diff.HasChanges {
		t.Fatalf("history comparison: %+v, %v", diff, err)
	}
	kv.data["/test/commits/broken"] = "{"
	_, err = ds.CompareCommits(ctx, "broken", "commit-0002")
	requireStoreCode(t, err, ErrCodeInternal)
	_, err = ds.CompareCommits(ctx, "commit-0001", "missing")
	requireStoreCode(t, err, ErrCodeNotFound)
}

func TestEtcdAuditFilteringAndCleanup(t *testing.T) {
	ds, kv := newFixtureEtcd()
	ctx := t.Context()
	base := time.Unix(1700000000, 0).UTC()
	kv.data["/test/audit/broken"] = "{"
	for i, event := range []AuditEvent{
		{User: "alice", Action: "commit", Result: "success"},
		{User: "alice", Action: "commit", Result: "success"},
		{User: "bob", Action: "commit", Result: "success"},
		{User: "alice", Action: "lock", Result: "success"},
		{User: "alice", Action: "commit", Result: "failed"},
		{User: "alice", Action: "commit", Result: "success"},
		{User: "alice", Action: "commit", Result: "success"},
	} {
		event.Timestamp = base.Add(time.Duration(i) * time.Second)
		if err := ds.LogAuditEvent(ctx, &event); err != nil || len(event.Key) != 26 {
			t.Fatalf("audit %d: %v, key %q", i, err, event.Key)
		}
	}
	opts := &AuditOptions{User: "alice", Action: "commit", Result: "success", StartTime: base.Add(time.Second), EndTime: base.Add(5 * time.Second)}
	for offset, want := range []time.Time{opts.EndTime, opts.StartTime} {
		opts.Limit, opts.Offset = 1, offset
		page, err := ds.ListAuditEvents(ctx, opts)
		if err != nil || len(page) != 1 || !page[0].Timestamp.Equal(want) {
			t.Fatalf("filtered page %d: %+v, %v", offset, page, err)
		}
	}
	if n, err := ds.CleanupAuditLog(ctx, opts.EndTime); err != nil || n != 5 || kv.data["/test/audit/broken"] != "{" {
		t.Fatalf("cleanup removed %d, %v", n, err)
	}
	events, err := ds.ListAuditEvents(ctx, nil)
	if err != nil || len(events) != 2 || !events[1].Timestamp.Equal(opts.EndTime) {
		t.Fatalf("cutoff record lost: %+v, %v", events, err)
	}
}

func TestEtcdLegacyLockBlocksTargetAccess(t *testing.T) {
	ds, kv := newFixtureEtcd()
	ctx := t.Context()
	kv.data["/test/lock"] = "legacy"
	kv.data["/test/lock/candidate"] = `{"session_id":"one","user":"alice"}`
	_, err := ds.GetLockInfo(ctx, LockTargetCandidate)
	requireStoreCode(t, err, ErrCodeConflict)
	delete(kv.data, "/test/lock")
	info, err := ds.GetLockInfo(ctx, LockTargetCandidate)
	if err != nil || !info.IsLocked || info.SessionID != "one" {
		t.Fatalf("candidate: %+v, %v", info, err)
	}
	info, err = ds.GetLockInfo(ctx, LockTargetRunning)
	if err != nil || info.IsLocked {
		t.Fatalf("running: %+v, %v", info, err)
	}
}
