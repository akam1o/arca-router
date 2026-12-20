package grpc

import (
	"context"

	apiv1 "github.com/akam1o/arca-router/api/v1"
	"github.com/akam1o/arca-router/pkg/datastore"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func (a *stateServiceAdapter) GetDatabaseStatus(ctx context.Context, _ *apiv1.GetDatabaseStatusRequest) (*apiv1.DatabaseStatus, error) {
	store, ok := a.server.store.(interface {
		DatabaseSource() datastore.SQLiteStatusSource
	})
	if !ok || store.DatabaseSource() == nil {
		return nil, status.Error(codes.Unimplemented, "database status requires SQLite")
	}
	s, err := store.DatabaseSource().SQLiteStatus(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil, status.FromContextError(ctx.Err()).Err()
		}
		return nil, status.Error(codes.Unavailable, "SQLite status unavailable")
	}
	return &apiv1.DatabaseStatus{
		Schema: s.Schema, Version: s.Version, Revisions: s.Revisions,
		MaxConfigurations: s.MaxConfigurations, StartupOverride: s.StartupOverride, Pending: s.Pending,
		DatabaseBytes: s.DatabaseBytes, WalBytes: s.WALBytes, FreeBytes: s.FreeBytes,
		WorkerRunning: s.WorkerRunning, Deleted: s.Deleted, ReclaimedBytes: s.ReclaimedBytes,
		BusyRetries: s.BusyRetries, Failures: s.Failures, CheckpointObserved: s.CheckpointObserved,
		CheckpointBusy: s.CheckpointBusy, CheckpointFrames: s.CheckpointFrames, CheckpointCopied: s.CheckpointCopied,
	}, nil
}

func (c *Client) GetDatabaseStatus(ctx context.Context) (*apiv1.DatabaseStatus, error) {
	ctx, cancel := contextWithDefaultTimeout(ctx)
	defer cancel()
	return c.state.GetDatabaseStatus(ctx, &apiv1.GetDatabaseStatusRequest{})
}
