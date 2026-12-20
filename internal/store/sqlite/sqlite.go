// Package sqlite implements the ConfigStore interface using SQLite.
// It bridges to the existing pkg/datastore SQLite implementation during
// the migration period.
package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/akam1o/arca-router/internal/commitpolicy"
	"github.com/akam1o/arca-router/internal/correlation"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/internal/store"
	pkgconfig "github.com/akam1o/arca-router/pkg/config"
	"github.com/akam1o/arca-router/pkg/datastore"
	"github.com/google/uuid"
)

// Store implements store.ConfigStore using the legacy datastore.
type Store struct {
	ds               datastore.Datastore
	legacyTextParser LegacyTextParserFunc
}

type versionedRunningReader interface {
	GetRunningWithVersion(context.Context) (*datastore.RunningConfig, uint64, error)
}

type commitHistoryCounter interface {
	CountCommitHistory(ctx context.Context) (uint64, error)
}

// Option customizes Store construction.
type Option func(*Store)

// LegacyTextParserFunc parses legacy set-command text into the canonical model.
type LegacyTextParserFunc func(text string) (*model.RouterConfig, error)

// WithLegacyTextParser sets the parser used for legacy set-command text.
func WithLegacyTextParser(parser LegacyTextParserFunc) Option {
	return func(s *Store) {
		s.legacyTextParser = parser
	}
}

// New creates a new SQLite store, wrapping the legacy datastore.
func New(ds datastore.Datastore, opts ...Option) *Store {
	s := &Store{
		ds: ds,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// NewFromPath creates a new SQLite store from a file path.
func NewFromPath(path string, opts ...Option) (*Store, error) {
	ds, err := datastore.NewDatastore(&datastore.Config{
		Backend:    datastore.BackendSQLite,
		SQLitePath: path,
	})
	if err != nil {
		return nil, fmt.Errorf("open sqlite datastore: %w", err)
	}
	return New(ds, opts...), nil
}

// CleanupEphemeralState removes lock and candidate rows left by a previous
// daemon process before this process starts accepting configuration changes.
func (s *Store) CleanupEphemeralState(ctx context.Context) error {
	cleaner, ok := s.ds.(interface {
		CleanupEphemeralState(context.Context) error
	})
	if !ok {
		return nil
	}
	if err := cleaner.CleanupEphemeralState(ctx); err != nil {
		return err
	}
	// Never apply an already expired tentative configuration at boot.
	if c := s.Confirmations(); c != nil {
		p, err := c.PendingConfirmation(ctx)
		if err != nil {
			return err
		}
		if p != nil && !time.Now().Before(p.Deadline) {
			return c.Expire(ctx, *p)
		}
	}
	return nil
}

func (s *Store) Confirmations() datastore.ConfirmationStore {
	c, _ := s.ds.(datastore.ConfirmationStore)
	if c != nil && !c.ConfirmationSupported() {
		return nil
	}
	return c
}

func (s *Store) GetLatestSnapshot(ctx context.Context) (*model.ConfigSnapshot, error) {
	var running *datastore.RunningConfig
	var version uint64
	var err error
	reader, versioned := s.ds.(versionedRunningReader)
	if versioned {
		running, version, err = reader.GetRunningWithVersion(ctx)
	} else {
		running, err = s.ds.GetRunning(ctx)
	}
	if err != nil {
		var dsErr *datastore.Error
		if errors.As(err, &dsErr) && dsErr.Code == datastore.ErrCodeNotFound {
			return nil, nil
		}
		return nil, err
	}
	if running == nil {
		return nil, nil
	}

	// Parse the stored config text into the new model
	cfg, err := s.parseStoredConfig(running.ConfigText)
	if err != nil {
		return nil, fmt.Errorf("parse stored config: %w", err)
	}

	if !versioned {
		// Preserve history-based versioning for backends such as etcd.
		version, err = s.latestSnapshotVersion(ctx)
		if err != nil {
			return nil, fmt.Errorf("load snapshot version: %w", err)
		}
	}

	snap := model.NewSnapshot(cfg, version, "system", "loaded from datastore")
	snap.CreatedAt = running.Timestamp
	return snap, nil
}

func (s *Store) latestSnapshotVersion(ctx context.Context) (uint64, error) {
	if counter, ok := s.ds.(commitHistoryCounter); ok {
		count, err := counter.CountCommitHistory(ctx)
		if err != nil {
			return 0, err
		}
		return snapshotVersionFromCommitCount(count), nil
	}
	return s.latestSnapshotVersionByPaging(ctx)
}

func snapshotVersionFromCommitCount(count uint64) uint64 {
	if count == 0 {
		return 1
	}
	return count
}

func (s *Store) latestSnapshotVersionByPaging(ctx context.Context) (uint64, error) {
	const pageSize = 1000

	offset := 0
	for {
		entries, err := s.ds.ListCommitHistory(ctx, &datastore.HistoryOptions{
			Limit:  pageSize,
			Offset: offset,
		})
		if err != nil {
			return 0, err
		}
		offset += len(entries)
		if len(entries) < pageSize {
			break
		}
	}
	if offset == 0 {
		return 1, nil
	}
	return uint64(offset), nil
}

func (s *Store) PrepareCommit(ctx context.Context, snap *model.ConfigSnapshot) (store.PreparedCommit, error) {
	return s.prepareCommit(ctx, snap, 0)
}

func (s *Store) PrepareConfirmed(ctx context.Context, snap *model.ConfigSnapshot, minutes uint32) (store.PreparedCommit, error) {
	if s.Confirmations() == nil || minutes == 0 || minutes > 65535 {
		return nil, fmt.Errorf("unsupported confirmed commit")
	}
	return s.prepareCommit(ctx, snap, minutes)
}

func (s *Store) prepareCommit(ctx context.Context, snap *model.ConfigSnapshot, minutes uint32) (store.PreparedCommit, error) {
	if snap == nil || snap.Config == nil {
		return nil, fmt.Errorf("snapshot is nil")
	}

	// Store set-command text so the legacy datastore users, including NETCONF,
	// can continue to read the same running_config rows.
	legacy := snap.Config.ToLegacyConfig()
	configText, err := pkgconfig.ToSetCommandsWithError(legacy)
	if err != nil {
		return nil, fmt.Errorf("serialize config: %w", err)
	}

	// Use the legacy commit mechanism
	ctx, correlationID := correlation.EnsureID(ctx)
	sessionID := "engine-" + uuid.NewString()
	req := &datastore.CommitRequest{
		ConfirmMinutes: minutes,
		SessionID:      sessionID,
		User:           snap.Author,
		Message:        snap.Message,
		CorrelationID:  correlationID,
	}

	if err := s.ds.AcquireLock(ctx, &datastore.LockRequest{
		Target:    datastore.LockTargetCandidate,
		SessionID: sessionID,
		User:      snap.Author,
		Timeout:   30 * time.Minute,
	}); err != nil {
		return nil, fmt.Errorf("acquire commit lock: %w", err)
	}

	if minutes != 0 {
		// Check that recovery can read the archive before touching VPP/FRR.
		if err := s.checkRollbackArchive(ctx); err != nil {
			_ = s.ds.ReleaseLock(context.Background(), datastore.LockTargetCandidate, sessionID)
			return nil, err
		}
	}
	if err := s.ds.SaveCandidate(ctx, sessionID, configText); err != nil {
		_ = s.ds.ReleaseLock(context.Background(), datastore.LockTargetCandidate, sessionID)
		return nil, fmt.Errorf("save candidate: %w", err)
	}

	var policy *commitpolicy.Candidate
	if d, ok := s.ds.(interface{ UsesRunningRetention() bool }); ok && d.UsesRunningRetention() {
		policy = commitpolicy.New(configText, legacy)
	}
	return &preparedCommit{
		policy:    policy,
		ds:        s.ds,
		sessionID: sessionID,
		req:       req,
	}, nil
}

func (s *Store) checkRollbackArchive(ctx context.Context) error {
	current, err := s.ds.GetRunning(ctx)
	if err != nil {
		return err
	}
	archived, err := s.GetCommit(ctx, current.CommitID)
	if err != nil {
		return err
	}
	if archived == nil || archived.Config == nil || archived.ConfigText != current.ConfigText {
		return fmt.Errorf("running configuration has no matching rollback archive")
	}
	return nil
}

func (s *Store) SaveCommit(ctx context.Context, snap *model.ConfigSnapshot) (string, error) {
	prepared, err := s.PrepareCommit(ctx, snap)
	if err != nil {
		return "", err
	}
	commitID, err := prepared.Commit(ctx)
	if err != nil {
		_ = prepared.Abort(context.Background())
		return "", err
	}
	return commitID, nil
}

func (s *Store) PrepareRollback(ctx context.Context, snap *model.ConfigSnapshot, targetCommitID string) (store.PreparedCommit, error) {
	if snap == nil || snap.Config == nil {
		return nil, fmt.Errorf("snapshot is nil")
	}
	if targetCommitID == "" {
		return nil, fmt.Errorf("target commit ID is required")
	}
	release := func() {}
	if ds, ok := s.ds.(interface {
		ReserveRollback(context.Context, string) (func(), error)
	}); ok {
		unpin, err := ds.ReserveRollback(ctx, targetCommitID)
		if err != nil {
			return nil, fmt.Errorf("reserve rollback target: %w", err)
		}
		release = sync.OnceFunc(unpin)
	} else if _, err := s.ds.GetCommit(ctx, targetCommitID); err != nil {
		return nil, fmt.Errorf("load rollback target: %w", err)
	}

	sessionID := "engine-" + uuid.NewString()
	ctx, correlationID := correlation.EnsureID(ctx)
	if err := s.ds.AcquireLock(ctx, &datastore.LockRequest{
		Target:    datastore.LockTargetCandidate,
		SessionID: sessionID,
		User:      snap.Author,
		Timeout:   30 * time.Minute,
	}); err != nil {
		release()
		return nil, fmt.Errorf("acquire rollback lock: %w", err)
	}

	return &preparedRollback{
		release:   release,
		ds:        s.ds,
		sessionID: sessionID,
		req: &datastore.RollbackRequest{
			SessionID:     sessionID,
			CommitID:      targetCommitID,
			User:          snap.Author,
			Message:       snap.Message,
			CorrelationID: correlationID,
		},
	}, nil
}

func (s *Store) GetCommit(ctx context.Context, commitID string) (*store.CommitRecord, error) {
	entry, err := s.ds.GetCommit(ctx, commitID)
	if err != nil {
		return nil, err
	}
	if entry == nil {
		return nil, nil
	}

	cfg, err := s.parseStoredConfig(entry.ConfigText)
	if err != nil {
		return nil, fmt.Errorf("parse commit config: %w", err)
	}

	return &store.CommitRecord{
		CommitID:   entry.CommitID,
		Config:     cfg,
		ConfigText: entry.ConfigText,
		Author:     entry.User,
		Message:    entry.Message,
		Timestamp:  entry.Timestamp,
		IsRollback: entry.IsRollback,
	}, nil
}

func (s *Store) ListCommits(ctx context.Context, opts *store.ListOptions) ([]*store.CommitRecord, error) {
	dsOpts := &datastore.HistoryOptions{}
	if opts != nil {
		dsOpts.Limit = opts.Limit
		dsOpts.Offset = opts.Offset
		dsOpts.User = opts.User
	}

	entries, err := s.ds.ListCommitHistory(ctx, dsOpts)
	if err != nil {
		return nil, err
	}

	records := make([]*store.CommitRecord, 0, len(entries))
	for _, e := range entries {
		records = append(records, &store.CommitRecord{
			CommitID:   e.CommitID,
			Author:     e.User,
			Message:    e.Message,
			Timestamp:  e.Timestamp,
			IsRollback: e.IsRollback,
		})
	}
	return records, nil
}

func (s *Store) AuditLog(ctx context.Context, event *store.AuditEvent) error {
	detailsJSON, err := json.Marshal(event.Details)
	if err != nil {
		return fmt.Errorf("marshal audit details: %w", err)
	}

	return s.ds.LogAuditEvent(ctx, &datastore.AuditEvent{
		Timestamp:     event.Timestamp,
		User:          event.User,
		SessionID:     event.SessionID,
		SourceIP:      event.SourceIP,
		CorrelationID: event.CorrelationID,
		Action:        event.Action,
		Result:        event.Result,
		ErrorCode:     event.ErrorCode,
		Details:       string(detailsJSON),
	})
}

func (s *Store) ListAuditEvents(ctx context.Context, opts *store.AuditOptions) ([]*store.AuditEvent, error) {
	var dsOpts *datastore.AuditOptions
	if opts != nil {
		dsOpts = &datastore.AuditOptions{
			Limit:     opts.Limit,
			Offset:    opts.Offset,
			StartTime: opts.StartTime,
			EndTime:   opts.EndTime,
			User:      opts.User,
			Action:    opts.Action,
			Result:    opts.Result,
		}
	}
	events, err := s.ds.ListAuditEvents(ctx, dsOpts)
	if err != nil {
		return nil, err
	}
	result := make([]*store.AuditEvent, 0, len(events))
	for _, event := range events {
		result = append(result, storeAuditEventFromDatastore(event))
	}
	return result, nil
}

func storeAuditEventFromDatastore(event *datastore.AuditEvent) *store.AuditEvent {
	if event == nil {
		return nil
	}
	result := &store.AuditEvent{
		ID:            event.ID,
		Key:           event.Key,
		Timestamp:     event.Timestamp,
		User:          event.User,
		SessionID:     event.SessionID,
		SourceIP:      event.SourceIP,
		CorrelationID: event.CorrelationID,
		Action:        event.Action,
		Result:        event.Result,
		ErrorCode:     event.ErrorCode,
		RawDetails:    event.Details,
	}
	if event.Details != "" {
		var details map[string]any
		if err := json.Unmarshal([]byte(event.Details), &details); err == nil {
			result.Details = details
			result.RawDetails = ""
		}
	}
	return result
}

func (s *Store) Close() error {
	return s.ds.Close()
}

// parseStoredConfig attempts to parse stored config as JSON (new format)
// or falls back to set-command text (legacy format).
func (s *Store) parseStoredConfig(text string) (*model.RouterConfig, error) {
	// Try JSON first (new format)
	trimmed := strings.TrimSpace(text)
	if isStoredJSONConfig(trimmed) {
		cfg, err := parseStoredJSONConfig(trimmed)
		if err != nil {
			return nil, err
		}
		return cfg, nil
	}

	// Fall back to legacy set-command text parsing
	return s.parseLegacyText(text)
}

func isStoredJSONConfig(text string) bool {
	return strings.HasPrefix(text, "{") || strings.HasPrefix(text, "[")
}

func parseStoredJSONConfig(text string) (*model.RouterConfig, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.DisallowUnknownFields()

	var cfg model.RouterConfig
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("decode stored JSON config: %w", err)
	}
	var trailing struct{}
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("decode stored JSON config: trailing data")
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("validate stored JSON config: %w", err)
	}
	return &cfg, nil
}

// parseLegacyText parses set-command format text using the existing parser.
func (s *Store) parseLegacyText(text string) (*model.RouterConfig, error) {
	if s.legacyTextParser != nil {
		return s.legacyTextParser(text)
	}
	return nil, fmt.Errorf("legacy text parser not initialized")
}

// Verify interface compliance at compile time.
var _ store.ConfigStore = (*Store)(nil)
var _ store.RollbackPreparer = (*Store)(nil)

// DatabaseSource is nil for backends without SQLite status.
func (s *Store) DatabaseSource() datastore.SQLiteStatusSource {
	source, _ := s.ds.(datastore.SQLiteStatusSource)
	return source
}

// Legacy returns the underlying legacy datastore for components that
// still need it during the migration period.
func (s *Store) Legacy() datastore.Datastore {
	return s.ds
}

// TimeNow is used for testing. In production it returns time.Now().
var TimeNow = time.Now

type preparedCommit struct {
	policy    *commitpolicy.Candidate
	ds        datastore.Datastore
	sessionID string
	req       *datastore.CommitRequest
}

func (p *preparedCommit) Commit(ctx context.Context) (string, error) {
	return p.ds.Commit(p.policy.Bind(ctx), p.req)
}

func (p *preparedCommit) Abort(ctx context.Context) error {
	deleteErr := p.ds.DeleteCandidate(ctx, p.sessionID)
	releaseErr := p.ds.ReleaseLock(ctx, datastore.LockTargetCandidate, p.sessionID)
	if deleteErr != nil {
		return deleteErr
	}
	return releaseErr
}

type preparedRollback struct {
	release   func()
	ds        datastore.Datastore
	sessionID string
	req       *datastore.RollbackRequest
}

func (p *preparedRollback) Commit(ctx context.Context) (string, error) {
	defer p.release()
	return p.ds.Rollback(ctx, p.req)
}

func (p *preparedRollback) Abort(ctx context.Context) error {
	defer p.release()
	return p.ds.ReleaseLock(ctx, datastore.LockTargetCandidate, p.sessionID)
}
