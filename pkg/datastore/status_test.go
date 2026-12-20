package datastore

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestSQLiteStatus(t *testing.T) {
	ctx := t.Context()
	for _, ds := range []*sqliteDatastore{
		openSQLiteDatastoreForTest(t, filepath.Join(t.TempDir(), "stable.db")),
		newV3TestStore(t),
	} {
		s, err := ds.SQLiteStatus(ctx)
		if err != nil || s.Version != 0 || s.Revisions != 0 || s.DatabaseBytes == 0 || s.WorkerRunning {
			t.Fatalf("empty: %+v %v", s, err)
		}
		if ds.v3 && (s.Schema != 3 || s.MaxConfigurations != 100) {
			t.Fatalf("default: %+v", s)
		}
		retentionCommit(t, ds, retentionCommand+"0", 0)
		id := retentionCommit(t, ds, retentionCommand+"1", 1)
		tx, err := ds.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		readCtx, cancel := context.WithTimeout(ctx, time.Second)
		s, err = ds.SQLiteStatus(readCtx)
		cancel()
		_ = tx.Rollback()
		if err != nil || s.Version != 2 || s.Revisions != 2 || !s.Pending || s.WALBytes == 0 || s.CheckpointObserved {
			t.Fatalf("during write: %+v %v", s, err)
		}
		if !ds.v3 {
			if s.Schema != 2 || s.MaxConfigurations != 0 {
				t.Fatalf("stable: %+v", s)
			}
			continue
		}
		if s.MaxConfigurations != 1 || ds.historyGC.checkpoint.Load() != nil {
			t.Fatalf("unexpected maintenance: %+v", s)
		}
		if err := ds.Confirm(ctx, id, "alice"); err != nil {
			t.Fatal(err)
		}
		ds.StartHistoryGC()
		deadline := time.Now().Add(5 * time.Second)
		for {
			s, err = ds.SQLiteStatus(ctx)
			if err != nil || time.Now().After(deadline) {
				t.Fatalf("worker: %+v %v", s, err)
			}
			if s.CheckpointObserved {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if !s.WorkerRunning || s.Pending || s.Revisions != 1 || s.Version != 2 || s.Deleted != 1 || s.MaxConfigurations != 1 {
			t.Fatalf("after GC: %+v", s)
		}
	}
}
