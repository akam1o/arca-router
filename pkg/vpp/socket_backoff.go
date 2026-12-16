package vpp

import (
	"context"
	"time"

	"go.fd.io/govpp/adapter"
)

// Retry immediately after short restarts, then ease off. The scheduled
// waits total 1.5 s per GoVPP connection loop, excluding readiness and I/O.
const (
	socketRetryInterval = 25 * time.Millisecond
	socketRetries       = 10 + 5 + 5 + 1
)

// GoVPP serializes Connect calls on its background connection loop. Keep
// per-socket state so unrelated routers and successful sessions start fresh.
type backoffSocket struct {
	adapter.VppAPI
	lifetime context.Context
	failures int
	next     time.Time
}

func (s *backoffSocket) Connect() error {
	// GoVPP already waits 25 ms and calls WaitReady before each retry.
	// Only wait out the remainder if the socket became ready sooner.
	if delay := time.Until(s.next); delay > 0 {
		select {
		case <-s.lifetime.Done():
			return s.lifetime.Err()
		case <-time.After(delay):
		}
	}
	if err := s.lifetime.Err(); err != nil {
		return err
	}
	if err := s.VppAPI.Connect(); err != nil {
		s.failures++
		delay := socketRetryInterval
		switch {
		case s.failures > 20:
			delay = 500 * time.Millisecond
		case s.failures > 15:
			delay = 100 * time.Millisecond
		case s.failures > 10:
			delay = 50 * time.Millisecond
		}
		s.next = time.Now().Add(delay)
		return err
	}
	s.failures = 0
	s.next = time.Time{}
	return nil
}
