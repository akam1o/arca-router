package main

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type confirmationClient interface {
	PendingCommit(context.Context) (string, time.Time, error)
	CommitConfirmed(context.Context, string, string, uint32) (string, uint64, error)
	ConfirmCommit(context.Context, string, string, string) error
}

func (sh *interactiveShell) commitConfirmed(ctx context.Context, args []string) error {
	minutes := uint64(10)
	if len(args) == 1 {
		var err error
		minutes, err = strconv.ParseUint(args[0], 10, 16)
		if err != nil || minutes == 0 {
			return fmt.Errorf("confirmed commit timeout must be 1..65535 minutes")
		}
	} else if len(args) != 0 {
		return fmt.Errorf("usage: commit confirmed [minutes]")
	}
	c, ok := sh.client.(confirmationClient)
	if !ok {
		return fmt.Errorf("confirmed commits unavailable")
	}
	if diff, _, err := sh.client.Diff(ctx, sh.sessionID); err == nil {
		printRetentionWarning(diff)
	}
	id, version, err := c.CommitConfirmed(ctx, sh.sessionID, currentUsername(), uint32(minutes))
	if err != nil {
		return fmt.Errorf("commit confirmed: %w", err)
	}
	fmt.Printf("commit %s (version %d) will roll back in %d minute(s) unless confirmed with 'commit'\n", shortCommitID(id), version, minutes)
	return nil
}

func (sh *interactiveShell) confirmPending(ctx context.Context) (bool, error) {
	c, ok := sh.client.(confirmationClient)
	if !ok {
		return false, nil
	}
	id, _, err := c.PendingCommit(ctx)
	// A v1.5.0 server cannot have an outstanding confirmed commit.
	if status.Code(err) == codes.Unimplemented {
		return false, nil
	}
	if err != nil || id == "" {
		return false, err
	}
	if err := c.ConfirmCommit(ctx, sh.sessionID, currentUsername(), id); err != nil {
		return false, fmt.Errorf("confirm pending commit: %w", err)
	}
	fmt.Printf("commit %s confirmed\n", shortCommitID(id))
	return true, nil
}

func (sh *interactiveShell) printPendingCheck(ctx context.Context) {
	client, ok := sh.client.(confirmationClient)
	if !ok {
		return
	}
	id, deadline, err := client.PendingCommit(ctx)
	if status.Code(err) == codes.Unimplemented {
		return
	}
	if err != nil {
		fmt.Println("commit safety warning: could not verify pending confirmation; check 'show system commit'")
	} else if id != "" {
		fmt.Printf("commit safety warning: 'commit check' leaves %s pending (rollback deadline %s); only a clean candidate can confirm it\n", shortCommitID(id), deadline.UTC().Format(time.RFC3339))
	}
}

func showSystemCommit(ctx context.Context, c showClient, args []string) error {
	if len(args) > 1 {
		return fmt.Errorf("usage: show system commit [limit]")
	}
	limit := 10
	if len(args) == 1 {
		var err error
		limit, err = parseHistoryLimit(args[0])
		if err != nil {
			return err
		}
	}
	if client, ok := c.(confirmationClient); ok {
		id, deadline, err := client.PendingCommit(ctx)
		if err != nil {
			return err
		}
		if id != "" {
			fmt.Printf("Pending confirmation: %s, rollback at %s\n", shortCommitID(id), deadline.UTC().Format(time.RFC3339))
		} else {
			fmt.Println("No pending confirmation")
		}
	}
	return printHistory(ctx, c, limit)
}

func printHistory(ctx context.Context, c showClient, limit int) error {
	entries, err := c.ListHistory(ctx, limit, 0)
	if err != nil {
		return err
	}
	for _, e := range entries {
		rb := ""
		if e.IsRollback {
			rb = " (rollback)"
		}
		fmt.Printf("  %s  %s  by %s%s  %s\n", shortCommitID(e.CommitID), e.Timestamp, e.User, rb, e.Message)
	}
	return nil
}
