package vpp

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"go.fd.io/govpp/adapter"
	"go.fd.io/govpp/core"
)

type unavailableSocket struct {
	adapter.VppAPI
	start    time.Time
	attempts []int64
	ready    bool
}

func (*unavailableSocket) SetMsgCallback(adapter.MsgCallback) {}
func (*unavailableSocket) WaitReady() error                   { return nil }
func (s *unavailableSocket) Connect() error {
	s.attempts = append(s.attempts, time.Since(s.start).Milliseconds())
	if s.ready {
		return nil
	}
	return errors.New("listener unavailable")
}

func TestGoVPPBackoffBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		raw := &unavailableSocket{start: time.Now()}
		sock := &backoffSocket{VppAPI: raw, lifetime: t.Context()}
		conn, events, err := core.AsyncConnect(sock, socketRetries, socketRetryInterval)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Disconnect()
		if event := <-events; event.State != core.Failed {
			t.Fatalf("expected retries to exhaust: %v", event)
		}
		want := []int64{0, 25, 50, 75, 100, 125, 150, 175, 200, 225, 250, 300, 350, 400, 450, 500, 600, 700, 800, 900, 1000, 1500}
		if !slices.Equal(raw.attempts, want) {
			t.Fatalf("unexpected dial times in ms: %v", raw.attempts)
		}
	})
}

func TestSocketBackoffResetAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		raw := &unavailableSocket{start: time.Now()}
		sock := &backoffSocket{VppAPI: raw, lifetime: ctx}
		for range 21 {
			if sock.Connect() == nil {
				t.Fatal("unexpected success")
			}
		}
		// A slow WaitReady already consumed the final interval.
		time.Sleep(time.Second)
		raw.ready = true
		start := time.Now()
		if err := sock.Connect(); err != nil {
			t.Fatal(err)
		}
		raw.ready = false
		_ = sock.Connect()
		_ = sock.Connect()
		if elapsed := time.Since(start); elapsed != 25*time.Millisecond {
			t.Fatalf("retry after success: %v", elapsed)
		}
		done := make(chan error, 1)
		go func() { done <- sock.Connect() }()
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) || len(raw.attempts) != 24 {
			t.Fatalf("cancel: %v, dial times %v", err, raw.attempts)
		}
	})
}
