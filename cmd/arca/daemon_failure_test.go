package main

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestShowDaemonUnavailable(t *testing.T) {
	// Keep sockaddr_un short on macOS, even under a long TMPDIR.
	dir, err := os.MkdirTemp("/tmp", "arca-cli-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	f := &cliFlags{grpcSocket: filepath.Join(dir, "daemon.sock")}
	l, err := net.Listen("unix", f.grpcSocket)
	if err != nil {
		t.Fatal(err)
	}
	const reason = "daemon restarting"
	server := grpc.NewServer(grpc.UnknownServiceHandler(func(any, grpc.ServerStream) error {
		return status.Error(codes.Unavailable, reason)
	}))
	done := make(chan error, 1)
	go func() { done <- server.Serve(l) }()
	defer func() {
		server.Stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	c, err := dialGRPC(f)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	sh := &interactiveShell{client: c, flags: f, mode: modeOperational}
	for _, cmd := range []string{
		"configuration", "interfaces eth0", "routing-instances", "routes", "route inet6",
		"bgp neighbors", "bgp summary", "bgp neighbor 192.0.2.1 routes", "bgp validation 192.0.2.0/24 65000",
		"ospf neighbor", "ospf3 neighbor", "vrrp", "bfd", "bfd status", "lcp", "ha", "class-of-service",
		"nat44 pool", "nat64 sessions", "evpn", "telemetry", "forwarding-path source 192.0.2.1 destination 198.51.100.1",
	} {
		if err := sh.processCommand(ctx, "show "+cmd); err == nil || !strings.Contains(err.Error(), reason) {
			t.Errorf("%s: %v", cmd, err)
		}
		if code := oneShotShow(ctx, c, strings.Fields(cmd)); code != ExitOperationError {
			t.Errorf("%s: exit %d", cmd, code)
		}
	}
	// The built-in path catalog remains available while the daemon restarts.
	if out := commandOutput(t, sh, "show telemetry paths"); !strings.Contains(out, "/config/running") {
		t.Error("missing local path catalog")
	}
	if code := runOneShotCommand(ctx, f, []string{"show", "interfaces"}); code != ExitOperationError {
		t.Fatalf("one-shot: %d", code)
	}
	sh.mode = modeConfiguration
	for _, cmd := range []string{"routes", "route", "bgp summary", "ospf neighbor", "vrrp", "bfd", "lcp", "ha", "nat44", "nat64", "evpn", "telemetry", "forwarding-path"} {
		if err := sh.processCommand(ctx, "show "+cmd); err == nil || !strings.Contains(err.Error(), "mode") {
			t.Errorf("%s: expected mode error, got %v", cmd, err)
		}
	}
	// These name configuration hierarchies, so they read the candidate.
	for _, cmd := range []string{"interfaces", "routing-instances", "class-of-service"} {
		if err := sh.processCommand(ctx, "show "+cmd); err == nil || !strings.Contains(err.Error(), reason) {
			t.Errorf("%s: %v", cmd, err)
		}
	}
}
