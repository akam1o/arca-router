package main

import (
	"context"
	"fmt"

	apiv1 "github.com/akam1o/arca-router/api/v1"
)

func showDatabase(ctx context.Context, client showClient) error {
	c, ok := client.(interface {
		GetDatabaseStatus(context.Context) (*apiv1.DatabaseStatus, error)
	})
	if !ok {
		return fmt.Errorf("database status unavailable")
	}
	d, err := c.GetDatabaseStatus(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("SQLite schema: %d   Running version: %d\n", d.Schema, d.Version)
	limit := "unlimited"
	if d.MaxConfigurations > 0 {
		limit = fmt.Sprint(d.MaxConfigurations)
	}
	if d.StartupOverride {
		limit += " (startup override)"
	}
	fmt.Printf("Revisions: %d   Limit including current: %s   Confirmation pending: %t\n", d.Revisions, limit, d.Pending)
	fmt.Printf("Main DB: %d bytes   WAL: %d bytes   Freelist: %d bytes\n", d.DatabaseBytes, d.WalBytes, d.FreeBytes)
	fmt.Printf("Worker running: %t   GC deleted: %d   Vacuum reclaimed: %d bytes\n", d.WorkerRunning, d.Deleted, d.ReclaimedBytes)
	fmt.Printf("Busy retries: %d   Maintenance failures: %d\n", d.BusyRetries, d.Failures)
	if d.CheckpointObserved {
		fmt.Printf("Last PASSIVE checkpoint: busy=%d copied=%d frames=%d\n", d.CheckpointBusy, d.CheckpointCopied, d.CheckpointFrames)
	} else {
		fmt.Println("Last PASSIVE checkpoint: not observed")
	}
	return nil
}
