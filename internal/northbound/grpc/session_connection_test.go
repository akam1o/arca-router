package grpc

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/akam1o/arca-router/internal/engine"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/stats"
)

func TestDisconnectReleasesOnlyInteractiveLock(t *testing.T) {
	path := fmt.Sprintf("/tmp/arca-disconnect-%d.sock", time.Now().UnixNano())
	lis, err := listenUnix(path)
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(engine.NewEngine(nil, testLogger()), nil, testLogger())
	done := make(chan error, 1)
	go func() { done <- s.Serve(lis) }()
	client, err := Dial(path)
	if err != nil {
		_ = lis.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		s.Stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	ctx := t.Context()
	scoped, err := client.CreateSession(WithConnectionLifetime(ctx), "cli")
	if err != nil {
		t.Fatal(err)
	}
	if err := client.AcquireLock(ctx, scoped, "cli"); err != nil {
		t.Fatal(err)
	}
	legacy, err := client.CreateSession(ctx, "api")
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		_, err := s.sessions.Get(scoped)
		if errors.Is(err, ErrSessionNotFound) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("interactive session survived connection teardown")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := s.AcquireLock(ctx, legacy, "api"); err != nil {
		t.Fatal(err)
	}
}

func TestSessionConnectionCleanup(t *testing.T) {
	m := NewSessionManager()
	s := &Server{sessions: m}
	h := sessionConnections{m}
	conn := h.TagConn(t.Context(), &stats.ConnTagInfo{})
	other := h.TagConn(t.Context(), &stats.ConnTagInfo{})
	open := func(ctx context.Context, scoped bool) string {
		t.Helper()
		if scoped {
			md, _ := metadata.FromOutgoingContext(WithConnectionLifetime(ctx))
			ctx = metadata.NewIncomingContext(ctx, md)
		}
		id, err := s.CreateSession(ctx, "alice")
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	owner := open(conn, true)
	unlocked := open(conn, true)
	legacy := open(conn, false)
	independent := open(other, true)
	if err := m.AcquireLock(owner); err != nil {
		t.Fatal(err)
	}
	h.HandleConn(conn, &stats.ConnBegin{})
	if err := m.AcquireLock(independent); err == nil {
		t.Fatal("stole a live session's lock")
	}
	h.HandleConn(conn, &stats.ConnEnd{})
	for _, id := range []string{owner, unlocked} {
		if _, err := m.Get(id); !errors.Is(err, ErrSessionNotFound) {
			t.Fatalf("connection-bound session survived: %v", err)
		}
	}
	if err := m.AcquireLock(independent); err != nil {
		t.Fatal(err)
	}
	h.HandleConn(conn, &stats.ConnEnd{})
	if err := m.AcquireLock(legacy); !errors.Is(err, ErrCandidateConflict) {
		t.Fatalf("unrelated session or lock affected: %v", err)
	}
	md, _ := metadata.FromOutgoingContext(WithConnectionLifetime(conn))
	if _, err := s.CreateSession(metadata.NewIncomingContext(conn, md), "alice"); !errors.Is(err, context.Canceled) {
		t.Fatalf("late create on closed connection: %v", err)
	}
	h.HandleConn(other, &stats.ConnEnd{})
	if err := m.AcquireLock(legacy); err != nil {
		t.Fatal(err)
	}
}
