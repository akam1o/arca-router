package main

import (
	"strings"
	"testing"

	grpcclient "github.com/akam1o/arca-router/internal/northbound/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestRollbackCandidateOnly(t *testing.T) {
	c := &fakeInteractiveClient{history: []grpcclient.CommitInfo{
		{CommitID: "now"}, {CommitID: "before", ConfigText: "set system host-name before"},
	}}
	sh := interactiveShell{mode: modeConfiguration, client: c, sessionID: "s", hasLock: true}
	for _, command := range []string{"rollback load", "rollback -1", "rollback load -1", "rollback 1000", "rollback 1 extra", "rollback load 1 extra", "rollback 0 extra", "rollback 2", "rollback load 2"} {
		if err := sh.processCommand(t.Context(), command); err == nil {
			t.Fatal("accepted", command)
		}
	}
	// "rollback load 1" is the 1.7 spelling of "rollback 1".
	for _, command := range []string{"rollback ?", "rollback 1", "rollback load 1", "rollback 0", "rollback"} {
		if err := sh.processCommand(t.Context(), command); err != nil {
			t.Fatal(command, err)
		}
	}
	if c.commitCalls != 0 || c.discardCalls != 2 || len(c.replaceTexts) != 2 || c.replaceTexts[0] != c.history[1].ConfigText || c.replaceTexts[1] != c.history[1].ConfigText {
		t.Fatalf("unexpected candidate or running changes: %d commits, %d discards, %q", c.commitCalls, c.discardCalls, c.replaceTexts)
	}
	if got := commandOutput(t, &sh, "rollback 1"); !strings.Contains(got, "running configuration unchanged") {
		t.Fatalf("rollback must say that it needs a commit: %q", got)
	}
}

func TestLostConfigurationSession(t *testing.T) {
	c := &fakeInteractiveClient{acquireLockErr: status.Error(codes.NotFound, "configuration session not found")}
	sh := interactiveShell{client: c, sessionID: "expired"}
	if err := sh.processCommand(t.Context(), "configure"); err == nil || sh.sessionID != "" || c.acquireLockCalls != 1 {
		t.Fatalf("missing session not cleared or command retried: %v", err)
	}
	c.acquireLockErr = nil
	if err := sh.processCommand(t.Context(), "configure"); err != nil || !sh.hasLock || c.createSessionCalls != 1 {
		t.Fatal("could not reenter configuration mode", err)
	}
	c.listHistoryErr = status.Error(codes.NotFound, "archive not found")
	if err := sh.processCommand(t.Context(), "rollback load 1"); err == nil || !sh.hasLock {
		t.Fatal("missing archive cleared active lock")
	}
	c.listHistoryErr = status.Error(codes.NotFound, "configuration session not found")
	sh.editPath = []string{"interfaces"}
	if err := sh.processCommand(t.Context(), "rollback 1"); err == nil || sh.hasLock || sh.mode != modeOperational || len(sh.editPath) != 0 || c.commitCalls != 0 {
		t.Fatal("session loss did not reset the prompt safely")
	}
}

func TestCommitCheckPreservesConfirmation(t *testing.T) {
	c := &testConfirmationClient{pending: "pending"}
	c.diffHasChanges = true
	c.diffText = "- set interfaces ge-0/0/0 unit 0 family inet address 192.0.2.1/24"
	sh := interactiveShell{mode: modeConfiguration, client: c, sessionID: "s", hasLock: true}
	if err := sh.processCommand(t.Context(), "commit check"); err != nil {
		t.Fatal(err)
	}
	if c.pending != "pending" || c.listHistoryCalls != 1 || c.validateCalls != 1 || c.commitCalls != 0 || c.discardCalls != 0 {
		t.Fatal("preflight skipped archive check or modified state")
	}
}

func TestManagementImpactWarnings(t *testing.T) {
	for line, want := range map[string]bool{
		"- set interfaces ge-0/0/0 unit 0 family inet address 192.0.2.1/24":   true,
		"+ set interfaces ge-0/0/0 disable":                                   true,
		"- set routing-options static route 198.18.0.1/32 next-hop 10.42.2.2": true,
		"+ set routing-options static route ::/0 next-hop 2001:db8::1":        true,
		"+ set interfaces ge-0/0/0 description test":                          false,
	} {
		out := strings.Join(formatChangeImpactPreview(line, true), "\n")
		if strings.Contains(out, "management access may be interrupted") != want {
			t.Errorf("unexpected warning for %q: %s", line, out)
		}
	}
}
