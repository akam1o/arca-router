package main

import (
	"context"
	"testing"
	"time"
)

type testConfirmationClient struct {
	fakeInteractiveClient
	minutes uint32
	pending string
}

func (c *testConfirmationClient) PendingCommit(context.Context) (string, time.Time, error) {
	return c.pending, time.Now().Add(time.Minute), nil
}
func (c *testConfirmationClient) CommitConfirmed(_ context.Context, _, _ string, minutes uint32) (string, uint64, error) {
	c.pending = "temporary"
	c.minutes = minutes
	return c.pending, 2, nil
}
func (c *testConfirmationClient) ConfirmCommit(_ context.Context, _, _, id string) error {
	if c.pending == id {
		c.pending = ""
	}
	return nil
}

func TestConfirmedCommitCLI(t *testing.T) {
	c := &testConfirmationClient{}
	sh := interactiveShell{client: c, mode: modeConfiguration, sessionID: "s"}
	for _, cmd := range []string{"commit confirmed 0", "commit confirmed 65536", "commit confirmed -1", "commit confirmed 1 check", "commit check confirmed"} {
		if err := sh.processCommand(t.Context(), cmd); err == nil {
			t.Fatal("accepted", cmd)
		}
	}
	for cmd, want := range map[string]uint32{"commit confirmed": 10, "commit confirmed 5": 5} {
		if err := sh.processCommand(t.Context(), cmd); err != nil || c.minutes != want {
			t.Fatalf("%s: %v", cmd, err)
		}
		if err := sh.processCommand(t.Context(), "run show system commit"); err != nil {
			t.Fatal(err)
		}
		if err := sh.processCommand(t.Context(), "commit"); err != nil || c.pending != "" {
			t.Fatalf("confirm: %v", err)
		}
	}
	sh.client = &fakeInteractiveClient{}
	if err := sh.processCommand(t.Context(), "commit confirmed"); err == nil {
		t.Fatal("fell back to ordinary commit")
	}
}
