package grpc

import (
	"context"
	"errors"
	"fmt"
	"time"

	apiv1 "github.com/akam1o/arca-router/api/v1"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/internal/store"
	"github.com/akam1o/arca-router/pkg/datastore"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var (
	errAwaitingConfirmation    = errors.New("pending confirmed commit; confirm with commit or wait for rollback")
	errUnsupportedConfirmation = errors.New("confirmed commit requires a persistent SQLite datastore")
)

type confirmationBackend interface {
	Confirmations() datastore.ConfirmationStore
	PrepareConfirmed(context.Context, *model.ConfigSnapshot, uint32) (store.PreparedCommit, error)
}

func (s *Server) confirmations() datastore.ConfirmationStore {
	if st, ok := s.store.(confirmationBackend); ok {
		return st.Confirmations()
	}
	return nil
}

func (s *Server) resumeConfirmation() error {
	s.confirmationMu.Lock()
	defer s.confirmationMu.Unlock()
	if c := s.confirmations(); c != nil {
		p, err := c.PendingConfirmation(context.Background())
		if err != nil {
			return err
		}
		if p != nil {
			s.scheduleConfirmationLocked(time.Until(p.Deadline))
		}
	}
	return nil
}

func (s *Server) scheduleConfirmationLocked(delay time.Duration) {
	if s.confirmationStopped {
		return
	}
	// Recheck wall time after clock adjustments. No polling while idle.
	var timer *time.Timer
	timer = time.AfterFunc(min(delay, time.Second), func() {
		s.confirmationMu.Lock()
		defer s.confirmationMu.Unlock()
		// A stopped callback may already be waiting for the mutex when a
		// later confirmed commit installs a new timer.
		if s.confirmationStopped || s.confirmationTimer != timer {
			return
		}
		s.checkConfirmationLocked()
	})
	s.confirmationTimer = timer
}

func (s *Server) checkConfirmationLocked() {
	s.confirmationTimer = nil
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := s.checkDeadlineLocked(ctx); err != nil {
		s.log.Error("confirmed commit recovery failed; retrying", "error", err)
		s.scheduleConfirmationLocked(time.Second)
	}
}

func (s *Server) checkDeadlineLocked(ctx context.Context) error {
	c := s.confirmations()
	p, err := c.PendingConfirmation(ctx)
	if err != nil || p == nil {
		return err
	}
	if delay := time.Until(p.Deadline); delay > 0 {
		s.scheduleConfirmationLocked(delay)
		return nil
	}
	target, err := s.store.GetCommit(ctx, p.PreviousID)
	if err != nil {
		return err
	}
	if target == nil || target.Config == nil {
		return fmt.Errorf("missing rollback target %s", p.PreviousID)
	}
	if s.hasCandidateChanges(target.Config) {
		if err := s.engine.Apply(ctx, target.Config, "system", "confirmed commit timed out"); err != nil {
			return err
		}
	}
	// Leave the safe configuration applied if persistence fails. The
	// durable pending marker still excludes writers until a retry succeeds.
	if err := c.Expire(ctx, *p); err != nil {
		return err
	}
	s.log.Warn("confirmed commit rolled back", "commit_id", p.CommitID, "target", p.PreviousID)
	return nil
}

func (a *configServiceAdapter) CommitConfirmed(ctx context.Context, r *apiv1.CommitConfirmedRequest) (*apiv1.CommitResponse, error) {
	if r.GetMinutes() == 0 || r.GetMinutes() > 65535 {
		return nil, status.Error(codes.InvalidArgument, "expected 1..65535 minutes")
	}
	id, v, err := a.server.commit(grpcCorrelationContext(ctx), r.GetSessionId(), grpcRequestUser(ctx, r.GetUser()), fmt.Sprintf("commit confirmed %d", r.GetMinutes()), r.GetMinutes())
	if err != nil {
		return nil, configEditStatusError(err)
	}
	return &apiv1.CommitResponse{CommitId: id, Version: v}, nil
}

func (a *configServiceAdapter) GetPendingCommit(ctx context.Context, _ *apiv1.GetPendingCommitRequest) (*apiv1.GetPendingCommitResponse, error) {
	resp := &apiv1.GetPendingCommitResponse{}
	if c := a.server.confirmations(); c != nil {
		p, err := c.PendingConfirmation(ctx)
		if err != nil {
			return nil, configEditStatusError(err)
		}
		if p != nil {
			resp.CommitId = p.CommitID
			resp.DeadlineUnix = p.Deadline.Unix()
		}
	}
	return resp, nil
}

func (a *configServiceAdapter) ConfirmCommit(ctx context.Context, r *apiv1.ConfirmCommitRequest) (*apiv1.CommitResponse, error) {
	s := a.server
	s.confirmationMu.Lock()
	defer s.confirmationMu.Unlock()
	c := s.confirmations()
	if c == nil {
		return nil, configEditStatusError(errUnsupportedConfirmation)
	}
	session, err := s.sessions.Get(r.GetSessionId())
	if err != nil {
		return nil, configEditStatusError(err)
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if !session.HasLock || !session.CandidateBaseSet || s.ensureCandidateBaseCurrentLocked(session) != nil {
		return nil, status.Error(codes.FailedPrecondition, "confirmation requires a current locked candidate")
	}
	cfg, err := s.parseConfigText(session.CandidateText)
	if err != nil || s.hasCandidateChanges(cfg) {
		return nil, status.Error(codes.FailedPrecondition, "discard pending edits before confirming")
	}
	user := sessionAuditUser(session, grpcRequestUser(ctx, r.GetUser()))
	if err := c.Confirm(ctx, r.GetCommitId(), user); err != nil {
		return nil, configEditStatusError(err)
	}
	if s.confirmationTimer != nil {
		s.confirmationTimer.Stop()
		s.confirmationTimer = nil
	}
	return &apiv1.CommitResponse{CommitId: r.GetCommitId(), Version: session.CandidateBaseVersion}, nil
}

func (c *Client) PendingCommit(ctx context.Context) (string, time.Time, error) {
	ctx, cancel := contextWithDefaultTimeout(ctx)
	defer cancel()
	r, err := c.config.GetPendingCommit(ctx, &apiv1.GetPendingCommitRequest{})
	if err != nil {
		return "", time.Time{}, err
	}
	return r.CommitId, time.Unix(r.DeadlineUnix, 0), nil
}

func (c *Client) CommitConfirmed(ctx context.Context, session, user string, minutes uint32) (string, uint64, error) {
	ctx, cancel := contextWithApplyTimeout(ctx)
	defer cancel()
	r, err := c.config.CommitConfirmed(ctx, &apiv1.CommitConfirmedRequest{SessionId: session, User: user, Minutes: minutes})
	if err != nil {
		return "", 0, err
	}
	return r.CommitId, r.Version, nil
}

func (c *Client) ConfirmCommit(ctx context.Context, session, user, id string) error {
	ctx, cancel := contextWithDefaultTimeout(ctx)
	defer cancel()
	_, err := c.config.ConfirmCommit(ctx, &apiv1.ConfirmCommitRequest{SessionId: session, User: user, CommitId: id})
	return err
}
