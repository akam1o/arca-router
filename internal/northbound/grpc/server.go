// Package grpc implements the internal gRPC API server for arca-routerd.
// This is the unified entry point for both arca and the NETCONF subsystem.
package grpc

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	apiv1 "github.com/akam1o/arca-router/api/v1"
	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	sbfrr "github.com/akam1o/arca-router/internal/southbound/frr"
	sbvpp "github.com/akam1o/arca-router/internal/southbound/vpp"
	"github.com/akam1o/arca-router/internal/store"
	"github.com/akam1o/arca-router/pkg/cli"
	pkgconfig "github.com/akam1o/arca-router/pkg/config"
	pkgfrr "github.com/akam1o/arca-router/pkg/frr"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
	"github.com/google/uuid"
	googlegrpc "google.golang.org/grpc"
)

// Server is the internal gRPC server that exposes configuration,
// session, and operational state services over a Unix socket.
type Server struct {
	confirmationMu      sync.Mutex
	confirmationTimer   *time.Timer
	confirmationStopped bool
	engine              *engine.Engine
	store               store.ConfigStore
	sessions            *SessionManager
	log                 *slog.Logger
	server              *googlegrpc.Server
	configParser        ConfigTextParserFunc
	stateCollector      interfaceStateCollector
	lcpSource           lcpReconciliationSource
	haSource            haStatusSource
	bfdSource           bfdOperationalSource
	qosSource           qosCapabilitySource
	routeReader         pkgfrr.RouteStatusReader
	bgpReader           pkgfrr.BGPSummaryStatusReader
	ospfReader          pkgfrr.OSPFNeighborStatusReader
	version             string
	started             time.Time
}

var (
	newOperationalVPPClient = func() pkgvpp.Client {
		return pkgvpp.NewGovppClient()
	}
	runOperationalVtyshCommand = runVtyshCommandReal
)

const (
	classOfServiceEnforcementIntentOnly    = "intent-only"
	classOfServiceEnforcementNotConfigured = "not configured"
	maxListHistoryLimit                    = 1000
	maxListAuditEventsLimit                = 1000
)

type interfaceStateCollector interface {
	CollectState(ctx context.Context) (map[string]*model.InterfaceState, error)
}

type lcpReconciliationSource interface {
	LCPReconciliationInfo() LCPReconciliationInfo
}

type haStatusSource interface {
	HAStatusInfo() HAStatusInfo
}

type bfdOperationalSource interface {
	BFDOperationalStatus() sbfrr.BFDOperationalStatus
}

type qosCapabilitySource interface {
	QoSCapabilityStatus() sbvpp.QoSCapabilityStatus
}

// NewServer creates a new gRPC server.
func NewServer(eng *engine.Engine, st store.ConfigStore, log *slog.Logger) *Server {
	return &Server{
		engine:       eng,
		store:        st,
		sessions:     NewSessionManager(),
		log:          log.With("component", "grpc"),
		configParser: ConfigTextParser,
		routeReader:  newOperationalRouteStatusReader(),
		bgpReader:    newOperationalBGPSummaryStatusReader(),
		ospfReader:   newOperationalOSPFNeighborStatusReader(),
		started:      time.Now(),
	}
}

// SetVersion sets the daemon version reported by GetSystemInfo.
func (s *Server) SetVersion(version string) {
	s.version = version
}

// SetConfigTextParser injects the parser used for set-command configuration text.
func (s *Server) SetConfigTextParser(parser ConfigTextParserFunc) {
	s.configParser = parser
}

// Serve starts the gRPC server on the given listener.
func (s *Server) Serve(lis net.Listener) error {
	return s.ServeWithOptions(lis)
}

// ServeWithOptions starts the gRPC server on the given listener with explicit
// transport options.
func (s *Server) ServeWithOptions(lis net.Listener, opts ...googlegrpc.ServerOption) error {
	if err := s.resumeConfirmation(); err != nil {
		return err
	}
	lis = wrapPeerCredentialListener(lis)
	opts = append(opts, googlegrpc.StatsHandler(sessionConnections{s.sessions}))
	s.server = googlegrpc.NewServer(opts...)
	apiv1.RegisterConfigServiceServer(s.server, &configServiceAdapter{server: s})
	apiv1.RegisterSessionServiceServer(s.server, &sessionServiceAdapter{server: s})
	stateAdapter := &stateServiceAdapter{server: s}
	apiv1.RegisterStateServiceServer(s.server, stateAdapter)
	apiv1.RegisterDiagnosticServiceServer(s.server, stateAdapter)
	apiv1.RegisterTelemetryServiceServer(s.server, &telemetryServiceAdapter{server: s})
	s.log.Info("gRPC server starting", slog.String("address", lis.Addr().String()))
	return s.server.Serve(lis)
}

// Stop gracefully stops the gRPC server.
func (s *Server) Stop() {
	if s.server != nil {
		s.server.GracefulStop()
	}
	s.confirmationMu.Lock()
	s.confirmationStopped = true
	if s.confirmationTimer != nil {
		s.confirmationTimer.Stop()
	}
	s.confirmationMu.Unlock()
}

// SetInterfaceStateCollector installs a managed interface state source.
func (s *Server) SetInterfaceStateCollector(collector interfaceStateCollector) {
	s.stateCollector = collector
}

// SetLCPReconciliationSource installs a VPP LCP reconciliation state source.
func (s *Server) SetLCPReconciliationSource(source lcpReconciliationSource) {
	s.lcpSource = source
}

// SetHAStatusSource installs a control-plane HA status source.
func (s *Server) SetHAStatusSource(source haStatusSource) {
	s.haSource = source
}

// SetBFDOperationalSource installs an FRR BFD operational state source.
func (s *Server) SetBFDOperationalSource(source bfdOperationalSource) {
	s.bfdSource = source
}

// SetQoSCapabilitySource installs a VPP QoS capability source.
func (s *Server) SetQoSCapabilitySource(source qosCapabilitySource) {
	s.qosSource = source
}

func newOperationalRouteStatusReader() pkgfrr.RouteStatusReader {
	return pkgfrr.NewVtyshRouteStatusReaderWithRunner(runOperationalVtyshBytesCommand)
}

func newOperationalBGPSummaryStatusReader() pkgfrr.BGPSummaryStatusReader {
	return pkgfrr.NewVtyshBGPSummaryStatusReaderWithRunner(runOperationalVtyshBytesCommand)
}

func newOperationalOSPFNeighborStatusReader() pkgfrr.OSPFNeighborStatusReader {
	return pkgfrr.NewVtyshOSPFNeighborStatusReaderWithRunner(runOperationalVtyshBytesCommand)
}

func runOperationalVtyshBytesCommand(ctx context.Context, command string) ([]byte, error) {
	output, err := runOperationalVtyshCommand(ctx, command)
	if err != nil {
		return nil, err
	}
	return []byte(output), nil
}

// --- ConfigService implementation ---

// GetRunning returns the current running configuration.
func (s *Server) GetRunning(ctx context.Context) (configText string, version uint64, err error) {
	return s.runningText(true)
}

// GetRunningUnredacted returns the current running configuration including
// credential material.
func (s *Server) GetRunningUnredacted(ctx context.Context) (configText string, version uint64, err error) {
	return s.runningText(false)
}

// GetCandidate returns the session candidate configuration.
func (s *Server) GetCandidate(ctx context.Context, sessionID string) (string, error) {
	session, err := s.sessions.Get(sessionID)
	if err != nil {
		return "", err
	}
	session.mu.RLock()
	defer session.mu.RUnlock()
	return session.CandidateText, nil
}

// EditCandidate applies set-command text to a session's candidate config.
func (s *Server) EditCandidate(ctx context.Context, sessionID, configText string) error {
	session, err := s.sessions.Get(sessionID)
	if err != nil {
		return err
	}

	session.mu.Lock()
	defer session.mu.Unlock()
	if !session.HasLock {
		return newCandidateConflictErrorf("session %s does not hold the candidate lock", sessionID)
	}
	if err := s.ensureCandidateBaseCurrentLocked(session); err != nil {
		return err
	}

	updated, err := applyCandidateCommand(session.CandidateText, configText)
	if err != nil {
		return wrapConfigInputErrorf(err, "edit candidate config")
	}
	session.CandidateText = updated
	return nil
}

// ReplaceCandidate replaces a session's candidate config with validated set-command text.
func (s *Server) ReplaceCandidate(ctx context.Context, sessionID, configText string) error {
	return s.ReplaceCandidateWithBase(ctx, sessionID, configText, 0)
}

// ReplaceCandidateWithBase replaces a session's candidate config only when the
// running config still matches the caller's expected base version. A zero
// expected version preserves the legacy unconditional replacement behavior.
func (s *Server) ReplaceCandidateWithBase(ctx context.Context, sessionID, configText string, expectedBaseVersion uint64) error {
	session, err := s.sessions.Get(sessionID)
	if err != nil {
		return err
	}

	session.mu.Lock()
	defer session.mu.Unlock()
	if !session.HasLock {
		return newCandidateConflictErrorf("session %s does not hold the candidate lock", sessionID)
	}
	if err := s.ensureExpectedRunningVersion(expectedBaseVersion); err != nil {
		return err
	}
	if err := s.ensureCandidateBaseCurrentLocked(session); err != nil {
		return err
	}

	cfg, err := s.parseConfigText(configText)
	if err != nil {
		return wrapConfigInputErrorf(err, "parse replacement config")
	}
	if err := s.engine.Validate(ctx, cfg); err != nil {
		return err
	}
	text, err := pkgconfig.ToSetCommandsWithError(cfg.ToLegacyConfig())
	if err != nil {
		return fmt.Errorf("serialize replacement config: %w", err)
	}
	if !session.CandidateBaseSet {
		s.setSessionCandidateBaseLocked(session, s.engine.RunningSnapshot())
	}
	session.CandidateText = text
	return nil
}

// Commit promotes the candidate configuration to running.
func (s *Server) Commit(ctx context.Context, sessionID, user, message string) (string, uint64, error) {
	return s.commit(ctx, sessionID, user, message, 0)
}

func (s *Server) commit(ctx context.Context, sessionID, user, message string, minutes uint32) (string, uint64, error) {
	s.confirmationMu.Lock()
	defer s.confirmationMu.Unlock()
	if s.confirmationTimer != nil {
		return "", 0, errAwaitingConfirmation
	}
	if minutes != 0 && s.confirmations() == nil {
		return "", 0, errUnsupportedConfirmation
	}
	session, err := s.sessions.Get(sessionID)
	if err != nil {
		return "", 0, err
	}

	session.mu.Lock()
	defer session.mu.Unlock()
	if !session.HasLock {
		return "", 0, newCandidateConflictErrorf("session %s does not hold the candidate lock", sessionID)
	}
	user = sessionAuditUser(session, user)

	// Parse the candidate config text using the existing pkg/config parser
	candidateText := session.CandidateText

	if !session.CandidateBaseSet {
		return "", 0, newConfigInputErrorf("no candidate configuration to commit")
	}
	if err := s.ensureCandidateBaseCurrentLocked(session); err != nil {
		return "", 0, err
	}

	// Parse candidate text into new config model
	newCfg, err := s.parseConfigText(candidateText)
	if err != nil {
		return "", 0, wrapConfigInputErrorf(err, "parse candidate config")
	}
	if err := s.engine.Validate(ctx, newCfg); err != nil {
		return "", 0, err
	}
	if !s.hasCandidateChanges(newCfg) {
		return "", 0, newConfigInputErrorf("no configuration changes to commit")
	}

	var prepared store.PreparedCommit
	if s.store != nil {
		version := uint64(1)
		if current := s.engine.RunningSnapshot(); current != nil {
			version = current.Version + 1
		}
		snapshot := model.NewSnapshot(newCfg, version, user, message)
		if minutes != 0 {
			prepared, err = s.store.(confirmationBackend).PrepareConfirmed(ctx, snapshot, minutes)
		} else {
			prepared, err = s.store.PrepareCommit(ctx, snapshot)
		}
		if err != nil {
			return "", 0, fmt.Errorf("prepare commit persistence: %w", err)
		}
		if err := s.ensureCandidateBaseCurrentLocked(session); err != nil {
			abortErr := prepared.Abort(context.Background())
			if abortErr != nil {
				return "", 0, fmt.Errorf("%w (abort failed: %v)", err, abortErr)
			}
			return "", 0, err
		}
		if !s.hasCandidateChanges(newCfg) {
			abortErr := prepared.Abort(context.Background())
			if abortErr != nil {
				return "", 0, fmt.Errorf("no configuration changes to commit (abort failed: %v)", abortErr)
			}
			return "", 0, newConfigInputErrorf("no configuration changes to commit")
		}
	}

	beforeSnap := s.engine.RunningSnapshot()

	// Apply via engine (diff + validate + apply atomically)
	if err := s.engine.Apply(ctx, newCfg, user, message); err != nil {
		if prepared != nil {
			_ = prepared.Abort(context.Background())
		}
		return "", 0, err
	}

	snap := s.engine.RunningSnapshot()
	commitID := ""
	if prepared != nil {
		commitID, err = prepared.Commit(ctx)
		if err != nil {
			abortErr := prepared.Abort(context.Background())
			if rollbackErr := s.rollbackToSnapshot(context.Background(), beforeSnap, user); rollbackErr != nil {
				return "", 0, fmt.Errorf("persist commit after apply: %w (rollback failed: %v)", err, rollbackErr)
			}
			if abortErr != nil {
				return "", 0, fmt.Errorf("persist commit after apply: %w (abort failed: %v)", err, abortErr)
			}
			return "", 0, fmt.Errorf("persist commit after apply: %w", err)
		}
	}
	if minutes != 0 {
		// The RPC may be cancelled after persistence. Schedule independently
		// of its context and before any fallible session maintenance.
		s.scheduleConfirmationLocked(0)
	}
	if err := s.resetSessionCandidateLocked(session); err != nil {
		return "", 0, err
	}
	return commitID, snap.Version, nil
}

// ValidateCandidate parses and validates the session candidate without applying it.
func (s *Server) ValidateCandidate(ctx context.Context, sessionID string) error {
	session, err := s.sessions.Get(sessionID)
	if err != nil {
		return err
	}
	session.mu.RLock()
	candidateText := session.CandidateText
	hasCandidate := session.CandidateBaseSet
	staleErr := s.ensureCandidateBaseCurrentLocked(session)
	session.mu.RUnlock()
	if !hasCandidate {
		return newConfigInputErrorf("no candidate configuration to validate")
	}
	if staleErr != nil {
		return staleErr
	}
	cfg, err := s.parseConfigText(candidateText)
	if err != nil {
		return wrapConfigInputErrorf(err, "parse candidate config")
	}
	return s.engine.Validate(ctx, cfg)
}

// Discard clears the candidate configuration for a session.
func (s *Server) Discard(ctx context.Context, sessionID string) error {
	session, err := s.sessions.Get(sessionID)
	if err != nil {
		return err
	}
	return s.resetSessionCandidate(session)
}

// Rollback reverts running configuration to a previous commit.
//
// Deprecated: scheduled for removal. Load the commit into the candidate and
// commit it instead.
func (s *Server) Rollback(ctx context.Context, sessionID, commitID, user, message string) (string, uint64, error) {
	s.confirmationMu.Lock()
	defer s.confirmationMu.Unlock()
	if s.confirmationTimer != nil {
		return "", 0, errAwaitingConfirmation
	}
	if s.store == nil {
		return "", 0, fmt.Errorf("%w: commit history is unavailable", ErrCommitHistoryUnavailable)
	}
	if commitID == "" {
		return "", 0, newConfigInputErrorf("commit ID is required")
	}
	session, err := s.sessions.Get(sessionID)
	if err != nil {
		return "", 0, err
	}

	session.mu.Lock()
	defer session.mu.Unlock()
	if !session.HasLock {
		return "", 0, newCandidateConflictErrorf("session %s does not hold the candidate lock", sessionID)
	}
	if err := s.ensureCandidateBaseCurrentLocked(session); err != nil {
		return "", 0, err
	}
	user = sessionAuditUser(session, user)
	if message == "" {
		message = fmt.Sprintf("rollback to commit %s", commitID)
	}

	record, err := s.store.GetCommit(ctx, commitID)
	if err != nil {
		return "", 0, fmt.Errorf("load rollback commit: %w", err)
	}
	if record == nil || record.Config == nil {
		return "", 0, newConfigInputErrorf("commit %s has no configuration", commitID)
	}
	newCfg := record.Config
	if err := s.engine.Validate(ctx, newCfg); err != nil {
		return "", 0, err
	}
	if !s.hasCandidateChanges(newCfg) {
		return "", 0, newConfigInputErrorf("rollback target matches running configuration")
	}

	version := uint64(1)
	if current := s.engine.RunningSnapshot(); current != nil {
		version = current.Version + 1
	}
	rollbackSnap := model.NewSnapshot(newCfg, version, user, message)
	var prepared store.PreparedCommit
	if rollbackStore, ok := s.store.(store.RollbackPreparer); ok {
		prepared, err = rollbackStore.PrepareRollback(ctx, rollbackSnap, commitID)
	} else {
		prepared, err = s.store.PrepareCommit(ctx, rollbackSnap)
	}
	if err != nil {
		return "", 0, fmt.Errorf("prepare rollback persistence: %w", err)
	}
	if err := s.ensureCandidateBaseCurrentLocked(session); err != nil {
		abortErr := prepared.Abort(context.Background())
		if abortErr != nil {
			return "", 0, fmt.Errorf("%w (abort failed: %v)", err, abortErr)
		}
		return "", 0, err
	}
	if !s.hasCandidateChanges(newCfg) {
		abortErr := prepared.Abort(context.Background())
		if abortErr != nil {
			return "", 0, fmt.Errorf("rollback target matches running configuration (abort failed: %v)", abortErr)
		}
		return "", 0, newConfigInputErrorf("rollback target matches running configuration")
	}

	beforeSnap := s.engine.RunningSnapshot()
	if err := s.engine.Apply(ctx, newCfg, user, message); err != nil {
		_ = prepared.Abort(context.Background())
		return "", 0, err
	}

	newCommitID, err := prepared.Commit(ctx)
	if err != nil {
		_ = prepared.Abort(context.Background())
		if rollbackErr := s.rollbackToSnapshot(context.Background(), beforeSnap, user); rollbackErr != nil {
			return "", 0, fmt.Errorf("persist rollback after apply: %w (engine rollback failed: %v)", err, rollbackErr)
		}
		return "", 0, fmt.Errorf("persist rollback after apply: %w", err)
	}

	snap := s.engine.RunningSnapshot()
	if err := s.resetSessionCandidateLocked(session); err != nil {
		return "", 0, err
	}
	if snap == nil {
		return newCommitID, 0, nil
	}
	return newCommitID, snap.Version, nil
}

// Diff returns a simple line-oriented diff between running and candidate config.
func (s *Server) Diff(ctx context.Context, sessionID string) (string, bool, error) {
	session, err := s.sessions.Get(sessionID)
	if err != nil {
		return "", false, err
	}
	running, _, err := s.runningText(false)
	if err != nil {
		return "", false, err
	}
	session.mu.RLock()
	candidate := session.CandidateText
	session.mu.RUnlock()
	diff := ConfigurationDiff(running, candidate)
	return diff, diff != "", nil
}

// ListHistory returns persisted commit history.
func (s *Server) ListHistory(ctx context.Context, limit, offset int) ([]CommitInfo, error) {
	boundedLimit, err := boundedListLimit("history", limit, maxListHistoryLimit)
	if err != nil {
		return nil, err
	}
	if offset < 0 {
		return nil, newConfigInputErrorf("invalid history offset: %d", offset)
	}
	if s.store == nil {
		return nil, nil
	}
	records, err := s.store.ListCommits(ctx, &store.ListOptions{Limit: boundedLimit, Offset: offset})
	if err != nil {
		return nil, err
	}
	entries := make([]CommitInfo, 0, len(records))
	for _, r := range records {
		entries = append(entries, CommitInfo{
			CommitID:   r.CommitID,
			User:       r.Author,
			Timestamp:  r.Timestamp,
			Message:    r.Message,
			IsRollback: r.IsRollback,
		})
	}
	return entries, nil
}

// GetCommit returns one persisted commit, including archived configuration text.
func (s *Server) GetCommit(ctx context.Context, commitID string) (CommitInfo, error) {
	commitID = strings.TrimSpace(commitID)
	if commitID == "" {
		return CommitInfo{}, newConfigInputErrorf("commit ID is required")
	}
	if s.store == nil {
		return CommitInfo{}, fmt.Errorf("%w: commit history is unavailable", ErrCommitHistoryUnavailable)
	}

	record, err := s.store.GetCommit(ctx, commitID)
	if err != nil {
		return CommitInfo{}, err
	}
	if record == nil {
		return CommitInfo{}, newConfigInputErrorf("commit %s not found", commitID)
	}

	configText, err := commitRecordConfigText(record)
	if err != nil {
		return CommitInfo{}, fmt.Errorf("serialize commit config: %w", err)
	}
	return CommitInfo{
		CommitID:   record.CommitID,
		User:       record.Author,
		Timestamp:  record.Timestamp,
		Message:    record.Message,
		IsRollback: record.IsRollback,
		ConfigText: configText,
	}, nil
}

func commitRecordConfigText(record *store.CommitRecord) (string, error) {
	if record == nil {
		return "", nil
	}
	// Revisions committed before 1.8 are stored in the earlier syntax. Listing
	// them from the model keeps every revision comparable with the running one.
	if record.Config != nil {
		return pkgconfig.ToSetCommandsWithError(record.Config.ToLegacyConfig())
	}
	return record.ConfigText, nil
}

// ListAuditEvents returns persisted audit events for export.
func (s *Server) ListAuditEvents(ctx context.Context, opts AuditLogOptions) ([]AuditEventInfo, error) {
	boundedLimit, err := boundedListLimit("audit", opts.Limit, maxListAuditEventsLimit)
	if err != nil {
		return nil, err
	}
	if opts.Offset < 0 {
		return nil, newConfigInputErrorf("invalid audit offset: %d", opts.Offset)
	}
	if s.store == nil {
		return nil, nil
	}
	events, err := s.store.ListAuditEvents(ctx, &store.AuditOptions{
		Limit:     boundedLimit,
		Offset:    opts.Offset,
		StartTime: opts.StartTime,
		EndTime:   opts.EndTime,
		User:      opts.User,
		Action:    opts.Action,
		Result:    opts.Result,
	})
	if err != nil {
		return nil, err
	}
	result := make([]AuditEventInfo, 0, len(events))
	for _, event := range events {
		if event == nil {
			continue
		}
		result = append(result, AuditEventInfo{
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
			Details:       event.Details,
			RawDetails:    event.RawDetails,
		})
	}
	return result, nil
}

func boundedListLimit(name string, limit, max int) (int, error) {
	if limit < 0 {
		return 0, newConfigInputErrorf("invalid %s limit: %d", name, limit)
	}
	if limit == 0 || limit > max {
		return max, nil
	}
	return limit, nil
}

// --- SessionService implementation ---

// CreateSession creates a new configuration session.
func (s *Server) CreateSession(ctx context.Context, user string) (string, error) {
	return s.sessions.create(user, sessionOwner(ctx))
}

// CloseSession closes a configuration session.
func (s *Server) CloseSession(ctx context.Context, sessionID string) error {
	return s.sessions.Close(sessionID)
}

// AcquireLock acquires the exclusive candidate lock for a session.
func (s *Server) AcquireLock(ctx context.Context, sessionID, user string) error {
	if err := s.sessions.AcquireLock(sessionID); err != nil {
		return err
	}
	session, err := s.sessions.Get(sessionID)
	if err != nil {
		_ = s.sessions.ReleaseLock(sessionID)
		return err
	}
	session.mu.Lock()
	if session.CandidateText == "" {
		if err := s.resetSessionCandidateLocked(session); err != nil {
			session.mu.Unlock()
			_ = s.sessions.ReleaseLock(sessionID)
			return err
		}
	} else if err := s.ensureCandidateBaseCurrentLocked(session); err != nil {
		session.mu.Unlock()
		_ = s.sessions.ReleaseLock(sessionID)
		return err
	}
	session.mu.Unlock()
	return nil
}

// ReleaseLock releases the candidate lock.
func (s *Server) ReleaseLock(ctx context.Context, sessionID string) error {
	return s.sessions.ReleaseLock(sessionID)
}

// GetInterfaces returns interface operational state.
func (s *Server) GetInterfaces(ctx context.Context, nameFilter string) ([]InterfaceInfo, error) {
	if s.stateCollector != nil {
		return s.getCollectedInterfaces(ctx, nameFilter)
	}

	return s.getDirectVPPInterfaces(ctx, nameFilter)
}

func (s *Server) getCollectedInterfaces(ctx context.Context, nameFilter string) ([]InterfaceInfo, error) {
	states, err := s.stateCollector.CollectState(ctx)
	if err != nil {
		return nil, fmt.Errorf("collect interface state: %w", err)
	}

	out := make([]InterfaceInfo, 0, len(states))
	for fallbackName, state := range states {
		if state == nil {
			continue
		}
		name := state.Name
		if name == "" {
			name = fallbackName
		}
		if name == "" {
			continue
		}
		if nameFilter != "" && name != nameFilter {
			continue
		}
		info := InterfaceInfo{
			LACPMembers: state.LACPMembers, FilterPackets: state.FilterPackets,
			Name:        name,
			AdminStatus: state.AdminStatus,
			OperStatus:  state.OperStatus,
			Speed:       state.Speed,
			MTU:         state.MTU,
			MAC:         state.MAC,
			QoSProfile:  state.QoSProfile,
			IPv4TableID: state.IPv4TableID,
			IPv6TableID: state.IPv6TableID,
		}
		if counters := state.Counters; counters != nil {
			info.RxPackets = counters.RxPackets
			info.TxPackets = counters.TxPackets
			info.RxBytes = counters.RxBytes
			info.TxBytes = counters.TxBytes
			info.RxErrors = counters.RxErrors
			info.TxErrors = counters.TxErrors
		}
		if queues := state.Queues; queues != nil {
			info.RxQueues = rxQueueInfosFromModel(queues.Rx)
			info.TxQueues = txQueueInfosFromModel(queues.Tx)
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func (s *Server) getDirectVPPInterfaces(ctx context.Context, nameFilter string) ([]InterfaceInfo, error) {
	client := newOperationalVPPClient()
	if err := client.Connect(ctx); err != nil {
		return nil, fmt.Errorf("connect to VPP: %w", err)
	}
	defer func() {
		if err := client.Close(); err != nil {
			s.log.Debug("failed to close VPP client", slog.Any("error", err))
		}
	}()

	ifaces, err := client.ListInterfaces(ctx)
	if err != nil {
		return nil, fmt.Errorf("list VPP interfaces: %w", err)
	}
	countersByIndex, err := client.ListInterfaceCounters(ctx)
	if err != nil {
		s.log.Debug("failed to list VPP interface counters", slog.Any("error", err))
	}
	queuesByIndex, err := client.ListInterfaceQueuePlacements(ctx)
	if err != nil {
		s.log.Debug("failed to list VPP interface queue placements", slog.Any("error", err))
	}

	out := make([]InterfaceInfo, 0, len(ifaces))
	for _, iface := range ifaces {
		if iface == nil {
			continue
		}
		if nameFilter != "" && iface.Name != nameFilter {
			continue
		}
		info := InterfaceInfo{
			Name:        iface.Name,
			AdminStatus: upDown(iface.AdminUp),
			OperStatus:  upDown(iface.LinkUp),
			MAC:         iface.MAC.String(),
			QoSProfile:  iface.QoSProfile,
		}
		if tableID, err := client.GetInterfaceTable(ctx, iface.SwIfIndex, false); err != nil {
			s.log.Debug("failed to get VPP interface IPv4 table", slog.String("interface", iface.Name), slog.Any("error", err))
		} else {
			info.IPv4TableID = tableID
		}
		if tableID, err := client.GetInterfaceTable(ctx, iface.SwIfIndex, true); err != nil {
			s.log.Debug("failed to get VPP interface IPv6 table", slog.String("interface", iface.Name), slog.Any("error", err))
		} else {
			info.IPv6TableID = tableID
		}
		if counters, ok := countersByIndex[iface.SwIfIndex]; ok {
			info.RxPackets = counters.RxPackets
			info.TxPackets = counters.TxPackets
			info.RxBytes = counters.RxBytes
			info.TxBytes = counters.TxBytes
			info.RxErrors = counters.RxErrors
			info.TxErrors = counters.TxErrors
		}
		if queues, ok := queuesByIndex[iface.SwIfIndex]; ok {
			info.RxQueues = rxQueueInfosFromVPP(queues.Rx)
			info.TxQueues = txQueueInfosFromVPP(queues.Tx)
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func rxQueueInfosFromModel(queues []model.InterfaceRxQueue) []InterfaceRxQueueInfo {
	infos := make([]InterfaceRxQueueInfo, 0, len(queues))
	for _, queue := range queues {
		infos = append(infos, InterfaceRxQueueInfo{
			QueueID:  queue.QueueID,
			WorkerID: queue.WorkerID,
			Mode:     queue.Mode,
		})
	}
	return infos
}

func txQueueInfosFromModel(queues []model.InterfaceTxQueue) []InterfaceTxQueueInfo {
	infos := make([]InterfaceTxQueueInfo, 0, len(queues))
	for _, queue := range queues {
		infos = append(infos, InterfaceTxQueueInfo{
			QueueID: queue.QueueID,
			Shared:  queue.Shared,
			Threads: append([]uint32(nil), queue.Threads...),
		})
	}
	return infos
}

func rxQueueInfosFromVPP(queues []pkgvpp.InterfaceRxQueuePlacement) []InterfaceRxQueueInfo {
	infos := make([]InterfaceRxQueueInfo, 0, len(queues))
	for _, queue := range queues {
		infos = append(infos, InterfaceRxQueueInfo{
			QueueID:  queue.QueueID,
			WorkerID: queue.WorkerID,
			Mode:     queue.Mode,
		})
	}
	return infos
}

func txQueueInfosFromVPP(queues []pkgvpp.InterfaceTxQueuePlacement) []InterfaceTxQueueInfo {
	infos := make([]InterfaceTxQueueInfo, 0, len(queues))
	for _, queue := range queues {
		infos = append(infos, InterfaceTxQueueInfo{
			QueueID: queue.QueueID,
			Shared:  queue.Shared,
			Threads: append([]uint32(nil), queue.Threads...),
		})
	}
	return infos
}

// GetRoutes returns routing table entries.
func (s *Server) GetRoutes(ctx context.Context, prefixFilter, protoFilter string) ([]RouteInfo, error) {
	var parsedPrefix string
	if strings.TrimSpace(prefixFilter) != "" {
		prefix, err := netip.ParsePrefix(strings.TrimSpace(prefixFilter))
		if err != nil {
			return nil, fmt.Errorf("invalid route prefix filter %q", prefixFilter)
		}
		parsedPrefix = prefix.String()
	}

	reader := s.routeReader
	if reader == nil {
		reader = newOperationalRouteStatusReader()
	}
	status, err := reader.ReadRouteStatus(ctx)
	if err != nil {
		return nil, err
	}
	if status == nil {
		return nil, nil
	}

	routes := make([]RouteInfo, 0, len(status.Routes))
	for _, route := range status.Routes {
		info := routeInfoFromFRRRoute(route)
		if parsedPrefix != "" && info.Prefix != parsedPrefix {
			continue
		}
		if !routeProtocolFilterMatches(info.Protocol, protoFilter) {
			continue
		}
		routes = append(routes, info)
	}
	sort.Slice(routes, func(i, j int) bool {
		return routeInfoSortKey(routes[i]) < routeInfoSortKey(routes[j])
	})
	return routes, nil
}

// GetBGPNeighbors returns BGP neighbor state.
func (s *Server) GetBGPNeighbors(ctx context.Context) ([]BGPNeighborInfo, error) {
	reader := s.bgpReader
	if reader == nil {
		reader = newOperationalBGPSummaryStatusReader()
	}
	status, err := reader.ReadBGPSummaryStatus(ctx)
	if err != nil {
		return nil, err
	}
	if status == nil {
		return nil, nil
	}
	neighbors := make([]BGPNeighborInfo, 0, len(status.Neighbors))
	for _, neighbor := range status.Neighbors {
		neighbors = append(neighbors, BGPNeighborInfo{
			PeerAddress:    neighbor.PeerAddress,
			PeerAS:         neighbor.PeerAS,
			State:          neighbor.State,
			UptimeSecs:     neighbor.UptimeSecs,
			PrefixReceived: neighbor.PrefixReceived,
			PrefixSent:     neighbor.PrefixSent,
		})
	}
	sort.Slice(neighbors, func(i, j int) bool {
		return neighbors[i].PeerAddress < neighbors[j].PeerAddress
	})
	return neighbors, nil
}

// GetOSPFNeighbors returns OSPFv2 or OSPFv3 neighbor state.
func (s *Server) GetOSPFNeighbors(ctx context.Context, addressFamily string) ([]OSPFNeighborInfo, error) {
	family, err := normalizeAddressFamily(addressFamily)
	if err != nil {
		return nil, err
	}
	reader := s.ospfReader
	if reader == nil {
		reader = newOperationalOSPFNeighborStatusReader()
	}
	status, err := reader.ReadOSPFNeighborStatus(ctx, family == addressFamilyIPv6)
	if err != nil {
		return nil, err
	}
	if status == nil {
		return nil, nil
	}
	neighbors := make([]OSPFNeighborInfo, 0, len(status.Neighbors))
	for _, neighbor := range status.Neighbors {
		neighbors = append(neighbors, OSPFNeighborInfo{
			RouterID:     neighbor.RouterID,
			Address:      neighbor.Address,
			Interface:    neighbor.Interface,
			State:        neighbor.State,
			Role:         neighbor.Role,
			Priority:     neighbor.Priority,
			DeadTimeSecs: neighbor.DeadTimeSecs,
			UptimeSecs:   neighbor.UptimeSecs,
		})
	}
	sort.Slice(neighbors, func(i, j int) bool {
		return ospfNeighborInfoSortKey(neighbors[i]) < ospfNeighborInfoSortKey(neighbors[j])
	})
	return neighbors, nil
}

// GetRouteText returns FRR routing table output.
func (s *Server) GetRouteText(ctx context.Context, protoFilter, addressFamily string) (string, error) {
	family, err := normalizeAddressFamily(addressFamily)
	if err != nil {
		return "", err
	}

	command := routeTextCommand(family)
	if protoFilter != "" {
		protocol, err := routeProtocolForFamily(protoFilter, family)
		if err != nil {
			return "", err
		}
		command += " " + protocol
	}
	return runOperationalVtyshCommand(ctx, command)
}

// GetBGPSummaryText returns FRR BGP summary output.
func (s *Server) GetBGPSummaryText(ctx context.Context) (string, error) {
	return runOperationalVtyshCommand(ctx, "show bgp summary")
}

func (s *Server) GetOriginValidation(ctx context.Context, prefix string, asn uint32) (string, error) {
	return pkgfrr.OriginValidation(ctx, prefix, asn)
}

// GetBGPNeighborText returns FRR BGP neighbor detail output.
func (s *Server) GetBGPNeighborText(ctx context.Context, peerAddress string) (string, error) {
	return s.GetBGPRoutesText(ctx, peerAddress, "")
}

func (s *Server) GetBGPRoutesText(ctx context.Context, peerAddress, view string) (string, error) {
	addr, err := netip.ParseAddr(peerAddress)
	if err != nil || addr.Zone() != "" || addr.Is4In6() {
		return "", fmt.Errorf("invalid BGP neighbor address %q", peerAddress)
	}
	switch view {
	case "":
		return runOperationalVtyshCommand(ctx, "show bgp neighbor "+addr.String())
	case "routes", "filtered-routes", "received-routes", "advertised-routes":
		family := "ipv4"
		if addr.Is6() {
			family = "ipv6"
		}
		return runOperationalVtyshCommand(ctx, fmt.Sprintf("show bgp %s unicast neighbors %s %s", family, addr, view))
	default:
		return "", fmt.Errorf("invalid BGP route view %q", view)
	}
}

// GetOSPFNeighborsText returns FRR OSPF neighbor output.
func (s *Server) GetOSPFNeighborsText(ctx context.Context, addressFamily string) (string, error) {
	family, err := normalizeAddressFamily(addressFamily)
	if err != nil {
		return "", err
	}
	if family == addressFamilyIPv6 {
		return runOperationalVtyshCommand(ctx, "show ipv6 ospf6 neighbor")
	}
	return runOperationalVtyshCommand(ctx, "show ip ospf neighbor")
}

// GetVRRPText returns FRR VRRP output.
func (s *Server) GetVRRPText(ctx context.Context) (string, error) {
	return runOperationalVtyshCommand(ctx, "show vrrp")
}

// GetBFDText returns FRR BFD output.
func (s *Server) GetBFDText(ctx context.Context, peerAddress string, brief, counters bool) (string, error) {
	if peerAddress != "" && brief {
		return "", fmt.Errorf("'show bfd peer' does not support brief output")
	}
	if brief && counters {
		return "", fmt.Errorf("'show bfd brief' does not support counters")
	}
	command := "show bfd peers"
	if peerAddress != "" {
		if _, err := netip.ParseAddr(peerAddress); err != nil {
			return "", fmt.Errorf("invalid BFD peer address %q", peerAddress)
		}
		command = "show bfd peer " + peerAddress
	}
	if brief {
		command += " brief"
	}
	if counters {
		command += " counters"
	}
	return runOperationalVtyshCommand(ctx, command)
}

// GetBFDStatus returns cached FRR BFD operational state.
func (s *Server) GetBFDStatus(ctx context.Context) (*BFDStatusInfo, error) {
	if s.bfdSource == nil {
		return nil, unsupportedOperationalStateError("FRR BFD operational state")
	}
	status := s.bfdSource.BFDOperationalStatus()
	info := &BFDStatusInfo{
		LastRun:           status.LastRun,
		ConfiguredPeers:   status.ConfiguredPeers,
		ObservedPeers:     status.ObservedPeers,
		UpPeers:           status.UpPeers,
		DownPeers:         status.DownPeers,
		SessionDownEvents: uint64(status.SessionDownEvents),
		RxFailPackets:     uint64(status.RxFailPackets),
		Issues:            append([]string(nil), status.Issues...),
		LastError:         status.LastError,
		Peers:             make([]BFDPeerInfo, 0, len(status.Peers)),
	}
	for _, peer := range status.Peers {
		info.Peers = append(info.Peers, BFDPeerInfo{
			Peer:              peer.Peer,
			LocalAddress:      peer.LocalAddress,
			Interface:         peer.Interface,
			VRF:               peer.VRF,
			Status:            peer.Status,
			Diagnostic:        peer.Diagnostic,
			RemoteDiagnostic:  peer.RemoteDiagnostic,
			Observed:          peer.Observed,
			Up:                peer.Up,
			SessionDownEvents: uint64(peer.SessionDownEvents),
			RxFailPackets:     uint64(peer.RxFailPackets),
		})
	}
	sort.Slice(info.Peers, func(i, j int) bool {
		return bfdPeerSortKey(info.Peers[i]) < bfdPeerSortKey(info.Peers[j])
	})
	return info, nil
}

func bfdPeerSortKey(peer BFDPeerInfo) string {
	return peer.Peer + "\x00" + peer.LocalAddress + "\x00" + peer.Interface + "\x00" + peer.VRF
}

// GetLCPReconciliation returns cached VPP LCP reconciliation state.
func (s *Server) GetLCPReconciliation(ctx context.Context) (*LCPReconciliationInfo, error) {
	if s.lcpSource == nil {
		return nil, unsupportedOperationalStateError("VPP LCP reconciliation state")
	}
	info := s.lcpSource.LCPReconciliationInfo()
	return &info, nil
}

// GetHAStatus returns cached control-plane HA convergence state.
func (s *Server) GetHAStatus(ctx context.Context) (*HAStatusInfo, error) {
	if s.haSource == nil {
		return nil, unsupportedOperationalStateError("control-plane HA state")
	}
	info := s.haSource.HAStatusInfo()
	return &info, nil
}

// GetRoutingInstances returns running routing-instance intent and table mapping.
func (s *Server) GetRoutingInstances(ctx context.Context) ([]RoutingInstanceInfo, error) {
	_ = ctx
	if s.engine == nil {
		return nil, nil
	}
	cfg := s.engine.Running()
	if cfg == nil || len(cfg.RoutingInstances) == 0 {
		return nil, nil
	}
	plans, err := model.RoutingInstanceTablePlans(cfg.RoutingInstances)
	if err != nil {
		return nil, err
	}

	instances := make([]RoutingInstanceInfo, 0, len(cfg.RoutingInstances))
	for _, name := range sortedRoutingInstanceNames(cfg.RoutingInstances) {
		instance := cfg.RoutingInstances[name]
		if instance == nil {
			continue
		}
		plan := plans[name]
		instances = append(instances, RoutingInstanceInfo{
			Name:               name,
			InstanceType:       runningRoutingInstanceType(instance),
			RouteDistinguisher: instance.RouteDistinguisher,
			IPv4TableID:        plan.TableID,
			IPv6TableID:        plan.TableID,
			ImportTargets:      routingInstanceImportTargets(instance),
			ExportTargets:      routingInstanceExportTargets(instance),
			ImportPolicies:     append([]string(nil), instance.VRFImport...),
			ExportPolicies:     append([]string(nil), instance.VRFExport...),
			Interfaces:         append([]string(nil), plan.Interfaces...),
		})
	}
	return instances, nil
}

// GetClassOfService returns running class-of-service intent.
func (s *Server) GetClassOfService(ctx context.Context) (*ClassOfServiceInfo, error) {
	info := &ClassOfServiceInfo{EnforcementStatus: classOfServiceEnforcementNotConfigured}
	s.applyClassOfServiceCapabilities(info)
	if s.engine == nil {
		return info, nil
	}
	cfg := s.engine.Running()
	if cfg == nil || cfg.ClassOfService == nil {
		return info, nil
	}

	cos := cfg.ClassOfService
	info.EnforcementStatus = cos.EnforcementStatus()
	policed := cos.PolicedProfiles()
	shaped := cos.ShapedProfiles()
	status := func(name string) string {
		if shaped[name] {
			return "linux-htb"
		}
		if policed[name] {
			return "output-policing"
		}
		return classOfServiceEnforcementIntentOnly
	}

	for _, name := range sortedForwardingClassNames(cos.ForwardingClasses) {
		fc := cos.ForwardingClasses[name]
		if fc == nil {
			continue
		}
		info.ForwardingClasses = append(info.ForwardingClasses, ClassOfServiceForwardingClassInfo{
			Name:  name,
			Queue: fc.Queue,
		})
	}

	for _, name := range sortedTrafficControlProfileNames(cos.TrafficControlProfiles) {
		profile := cos.TrafficControlProfiles[name]
		if profile == nil {
			continue
		}
		info.TrafficControlProfiles = append(info.TrafficControlProfiles, ClassOfServiceTrafficControlProfileInfo{
			Name:         name,
			ShapingRate:  profile.ShapingRate,
			PolicingRate: profile.PolicingRate, BurstSize: profile.BurstSize, MarkDSCP: profile.MarkDSCP,
			SchedulerMap: profile.SchedulerMap,
			PriorityDSCP: profile.PriorityDSCP, PriorityRate: profile.PriorityRate, DefaultRate: profile.DefaultRate,
			EnforcementStatus: status(name),
		})
	}

	for _, name := range sortedClassOfServiceInterfaceNames(cos.Interfaces) {
		iface := cos.Interfaces[name]
		if iface == nil {
			continue
		}
		info.Interfaces = append(info.Interfaces, ClassOfServiceInterfaceInfo{
			Name:                        name,
			OutputTrafficControlProfile: iface.OutputTrafficControlProfile,
			EnforcementStatus:           status(iface.OutputTrafficControlProfile),
		})
	}

	return info, nil
}

func (s *Server) applyClassOfServiceCapabilities(info *ClassOfServiceInfo) {
	if info == nil || s.qosSource == nil {
		return
	}
	status := s.qosSource.QoSCapabilityStatus()
	info.Capabilities = &ClassOfServiceCapabilitiesInfo{
		MetadataBindingSupported: status.Capabilities.MetadataBinding,
		QueueSchedulerSupported:  status.Capabilities.QueueScheduler,
		PolicerSupported:         status.Capabilities.Policer,
		CountersSupported:        status.Capabilities.OperationalCounters,
		LastCheck:                status.LastCheck,
		LastError:                status.LastError,
		Diagnostics:              append([]string(nil), status.Capabilities.Diagnostics...),
	}
	if status.LastError != "" {
		info.Capabilities.Diagnostics = append(info.Capabilities.Diagnostics, "capability detection failed: "+status.LastError)
	}
}

// GetSystemInfo returns basic system information.
func (s *Server) GetSystemInfo(ctx context.Context) (*SystemInfo, error) {
	info := &SystemInfo{Version: "unknown"}
	if s.version != "" {
		info.Version = s.version
	}
	if !s.started.IsZero() {
		info.UptimeSecs = uint64(time.Since(s.started).Seconds())
	}
	if s.engine == nil {
		return info, nil
	}
	cfg := s.engine.Running()
	if cfg.System != nil {
		info.Hostname = cfg.System.HostName
	}
	return info, nil
}

func unsupportedOperationalStateError(name string) error {
	return fmt.Errorf("%s is not available via gRPC yet; use VPP/FRR tools directly or NETCONF <get> for configuration-derived state", name)
}

const (
	addressFamilyIPv4 = "inet"
	addressFamilyIPv6 = "inet6"
)

var validIPv4RouteProtocols = map[string]bool{
	"bgp":       true,
	"ospf":      true,
	"static":    true,
	"connected": true,
	"kernel":    true,
}

var validIPv6RouteProtocols = map[string]string{
	"bgp":       "bgp",
	"ospf3":     "ospf6",
	"ospf6":     "ospf6",
	"static":    "static",
	"connected": "connected",
	"kernel":    "kernel",
}

func normalizeAddressFamily(addressFamily string) (string, error) {
	switch addressFamily {
	case "", addressFamilyIPv4:
		return addressFamilyIPv4, nil
	case addressFamilyIPv6:
		return addressFamilyIPv6, nil
	default:
		return "", fmt.Errorf("invalid address family %q", addressFamily)
	}
}

func routeTextCommand(addressFamily string) string {
	if addressFamily == addressFamilyIPv6 {
		return "show ipv6 route"
	}
	return "show ip route"
}

func routeInfoFromFRRRoute(route pkgfrr.RouteStatusEntry) RouteInfo {
	return RouteInfo{
		Prefix:    route.Prefix,
		NextHop:   route.NextHop,
		Protocol:  normalizeRouteProtocolName(route.Protocol),
		Metric:    route.Metric,
		Interface: route.Interface,
		Active:    route.Active,
	}
}

func routeProtocolFilterMatches(protocol, filter string) bool {
	filter = normalizeRouteProtocolName(filter)
	if filter == "" {
		return true
	}
	return normalizeRouteProtocolName(protocol) == filter
}

func normalizeRouteProtocolName(protocol string) string {
	protocol = strings.ToLower(strings.TrimSpace(protocol))
	switch protocol {
	case "connect", "direct", "directlyconnected":
		return "connected"
	case "ospfv3", "ospf3":
		return "ospf6"
	default:
		return protocol
	}
}

func routeInfoSortKey(route RouteInfo) string {
	return route.Prefix + "\x00" + route.Protocol + "\x00" + route.NextHop + "\x00" + route.Interface
}

func routeProtocolForFamily(protocol, addressFamily string) (string, error) {
	if addressFamily == addressFamilyIPv6 {
		frrProtocol, ok := validIPv6RouteProtocols[protocol]
		if !ok {
			return "", fmt.Errorf("invalid route protocol %q for %s", protocol, addressFamily)
		}
		return frrProtocol, nil
	}
	if !validIPv4RouteProtocols[protocol] {
		return "", fmt.Errorf("invalid route protocol %q", protocol)
	}
	return protocol, nil
}

func sortedForwardingClassNames(classes map[string]*model.ForwardingClass) []string {
	names := make([]string, 0, len(classes))
	for name := range classes {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func sortedTrafficControlProfileNames(profiles map[string]*model.TrafficControlProfile) []string {
	names := make([]string, 0, len(profiles))
	for name := range profiles {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func sortedClassOfServiceInterfaceNames(interfaces map[string]*model.CoSInterface) []string {
	names := make([]string, 0, len(interfaces))
	for name := range interfaces {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func sortedRoutingInstanceNames(instances map[string]*model.RoutingInstance) []string {
	names := make([]string, 0, len(instances))
	for name := range instances {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func runningRoutingInstanceType(instance *model.RoutingInstance) string {
	if instance == nil || instance.InstanceType == "" {
		return "vrf"
	}
	return instance.InstanceType
}

func routingInstanceImportTargets(instance *model.RoutingInstance) []string {
	if instance == nil {
		return nil
	}
	targets := make([]string, 0, len(instance.VRFTargetImport)+1)
	if instance.VRFTarget != "" {
		targets = append(targets, instance.VRFTarget)
	}
	targets = append(targets, instance.VRFTargetImport...)
	return targets
}

func routingInstanceExportTargets(instance *model.RoutingInstance) []string {
	if instance == nil {
		return nil
	}
	targets := make([]string, 0, len(instance.VRFTargetExport)+1)
	if instance.VRFTarget != "" {
		targets = append(targets, instance.VRFTarget)
	}
	targets = append(targets, instance.VRFTargetExport...)
	return targets
}

func upDown(up bool) string {
	if up {
		return "up"
	}
	return "down"
}

func runVtyshCommandReal(ctx context.Context, command string) (string, error) {
	path, err := exec.LookPath("vtysh")
	if err != nil {
		return "", fmt.Errorf("vtysh not found in PATH: %w", err)
	}

	cmdCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, path, "-c", command)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if cmdCtx.Err() == context.DeadlineExceeded {
			if detail != "" {
				return "", fmt.Errorf("vtysh command timed out: %s", detail)
			}
			return "", fmt.Errorf("vtysh command timed out")
		}
		if detail != "" {
			return stdout.String(), fmt.Errorf("vtysh command %q failed: %w: %s", command, err, detail)
		}
		return stdout.String(), fmt.Errorf("vtysh command %q failed: %w", command, err)
	}

	return stdout.String(), nil
}

func (s *Server) runningText(redactSecrets bool) (string, uint64, error) {
	snap := s.engine.RunningSnapshot()
	if snap == nil || snap.Config == nil {
		return "", 0, nil
	}
	legacyCfg := snap.Config.ToLegacyConfig()
	var (
		text string
		err  error
	)
	if redactSecrets {
		text, err = pkgconfig.ToSetCommandsRedactedWithError(legacyCfg)
	} else {
		text, err = pkgconfig.ToSetCommandsWithError(legacyCfg)
	}
	if err != nil {
		return "", 0, fmt.Errorf("serialize running config: %w", err)
	}
	return text, snap.Version, nil
}

func (s *Server) latestRunningCommitID(ctx context.Context) string {
	if s.store == nil {
		return ""
	}
	records, err := s.store.ListCommits(ctx, &store.ListOptions{Limit: 1})
	if err != nil || len(records) == 0 || records[0] == nil {
		return ""
	}
	return records[0].CommitID
}

func sessionAuditUser(session *Session, requestedUser string) string {
	if session != nil && strings.TrimSpace(session.User) != "" {
		return session.User
	}
	return requestedUser
}

func (s *Server) resetSessionCandidate(session *Session) error {
	session.mu.Lock()
	err := s.resetSessionCandidateLocked(session)
	session.mu.Unlock()
	return err
}

func (s *Server) resetSessionCandidateLocked(session *Session) error {
	snap := s.engine.RunningSnapshot()
	text := ""
	if snap != nil && snap.Config != nil {
		var err error
		text, err = pkgconfig.ToSetCommandsWithError(snap.Config.ToLegacyConfig())
		if err != nil {
			return fmt.Errorf("serialize running config: %w", err)
		}
	}
	s.setSessionCandidateBaseLocked(session, snap)
	session.CandidateText = text
	return nil
}

func (s *Server) setSessionCandidateBaseLocked(session *Session, snap *model.ConfigSnapshot) {
	session.CandidateBaseSet = true
	if snap == nil {
		session.CandidateBaseVersion = 0
		session.CandidateBaseHash = [32]byte{}
	} else {
		session.CandidateBaseVersion = snap.Version
		session.CandidateBaseHash = snap.Hash
	}
}

func (s *Server) ensureCandidateBaseCurrentLocked(session *Session) error {
	if !session.CandidateBaseSet {
		return nil
	}
	snap := s.engine.RunningSnapshot()
	var version uint64
	var hash [32]byte
	if snap != nil {
		version = snap.Version
		hash = snap.Hash
	}
	if session.CandidateBaseVersion != version || session.CandidateBaseHash != hash {
		return newCandidateConflictErrorf("candidate configuration is stale: running configuration changed from version %d to %d; discard or reload the candidate before editing", session.CandidateBaseVersion, version)
	}
	return nil
}

func (s *Server) ensureExpectedRunningVersion(expectedBaseVersion uint64) error {
	if expectedBaseVersion == 0 {
		return nil
	}
	var version uint64
	if snap := s.engine.RunningSnapshot(); snap != nil {
		version = snap.Version
	}
	if expectedBaseVersion != version {
		return newCandidateConflictErrorf("candidate configuration is stale: running configuration changed from version %d to %d; discard or reload the candidate before editing", expectedBaseVersion, version)
	}
	return nil
}

func (s *Server) hasCandidateChanges(candidate *model.RouterConfig) bool {
	snap := s.engine.RunningSnapshot()
	var running *model.RouterConfig
	if snap != nil {
		running = snap.Config
	}
	return engine.ComputeDiff(running, candidate).HasChanges()
}

func (s *Server) rollbackToSnapshot(ctx context.Context, snap *model.ConfigSnapshot, user string) error {
	cfg := model.NewRouterConfig()
	if snap != nil && snap.Config != nil {
		cfg = snap.Config
	}
	return s.engine.Apply(ctx, cfg, user, "rollback failed commit persistence")
}

func applyCandidateCommand(candidate, commandText string) (string, error) {
	lines := normalizeConfigLines(candidate)
	commands := strings.Split(commandText, "\n")
	for _, command := range commands {
		command = strings.TrimSpace(command)
		if command == "" {
			continue
		}
		parts, err := cli.TokenizeCommand(command)
		if err != nil {
			return "", err
		}
		if len(parts) == 0 {
			continue
		}
		switch parts[0] {
		case "set":
			if len(parts) < 2 {
				return "", fmt.Errorf("'set' requires arguments")
			}
			has := func(path ...string) bool {
				return containsPrefix(lines, "set "+cli.NormalizeConfigPath(path))
			}
			for _, edit := range pkgconfig.CanonicalSet(parts[1:], has) {
				if edit.Delete {
					lines = removePrefix(lines, "set "+cli.NormalizeConfigPath(edit.Path))
					continue
				}
				lines, err = setCandidateLine(lines, edit.Path)
				if err != nil {
					return "", err
				}
			}
		case "delete":
			if _, err := cli.ParseDeleteCommand(parts[1:], nil); err != nil {
				return "", err
			}
			for _, path := range pkgconfig.CanonicalDelete(parts[1:]) {
				lines = removePrefix(lines, "set "+cli.NormalizeConfigPath(path))
			}
		default:
			return "", fmt.Errorf("unsupported candidate command: %s", parts[0])
		}
	}
	return strings.Join(lines, "\n"), nil
}

// setCandidateLine adds one statement in the current syntax to the candidate.
func setCandidateLine(lines []string, path []string) ([]string, error) {
	if pkgconfig.IsPasswordPrompt(path) {
		return nil, fmt.Errorf("plain-text-password prompts for the password in the interactive CLI; use plain-text-password-value <password> here")
	}
	line, err := pkgconfig.ProtectSecretsInSetCommand("set " + cli.NormalizeConfigPath(path))
	if err != nil {
		return nil, err
	}
	if parts, err := cli.TokenizeCommand(line); err == nil && len(parts) > 1 {
		path = parts[1:]
	}
	// Replacing a match or action must not move the term past a
	// catch-all. Rewrite the original line at its current position.
	if len(path) >= 9 && path[0] == "firewall" && path[5] == "term" {
		key := "set " + cli.NormalizeConfigPath(path[:len(path)-1])
		for i, prev := range lines {
			if cli.MatchesPrefix(prev, key) {
				lines[i] = line
				return lines, nil
			}
		}
	}
	if rules := replacementRules(path); len(rules) > 0 {
		lines = removeMatchingRules(lines, rules)
	}
	// A statement that only opens a container is implied by the statements
	// inside it, and is not listed next to them.
	if containsPrefix(lines, line) {
		return lines, nil
	}
	filtered := lines[:0]
	for _, prev := range lines {
		if !cli.MatchesPrefix(line, prev) {
			filtered = append(filtered, prev)
		}
	}
	return append(filtered, line), nil
}

func containsPrefix(lines []string, prefix string) bool {
	for _, line := range lines {
		if cli.MatchesPrefix(line, prefix) {
			return true
		}
	}
	return false
}

func removePrefix(lines []string, prefix string) []string {
	filtered := lines[:0]
	for _, line := range lines {
		if !cli.MatchesPrefix(line, prefix) {
			filtered = append(filtered, line)
		}
	}
	return filtered
}

type replacementRule func(line string) bool

func removeMatchingRules(lines []string, rules []replacementRule) []string {
	filtered := lines[:0]
	for _, line := range lines {
		matched := false
		for _, rule := range rules {
			if rule(line) {
				matched = true
				break
			}
		}
		if !matched {
			filtered = append(filtered, line)
		}
	}
	return filtered
}

func containsLine(lines []string, target string) bool {
	for _, line := range lines {
		if line == target {
			return true
		}
	}
	return false
}

func replacementRules(path []string) []replacementRule {
	if len(path) >= 3 && path[0] == "routing-instances" && path[2] == "vrf-target" {
		if len(path) >= 4 && (path[3] == "import" || path[3] == "export") {
			return nil
		}
		instanceName := path[1]
		return []replacementRule{func(line string) bool {
			parts, err := cli.TokenizeCommand(line)
			if err != nil {
				return false
			}
			return len(parts) == 5 &&
				parts[0] == "set" &&
				parts[1] == "routing-instances" &&
				parts[2] == instanceName &&
				parts[3] == "vrf-target"
		}}
	}

	prefixes := replacementPrefixes(path)
	if len(prefixes) == 0 {
		return nil
	}
	rules := make([]replacementRule, 0, len(prefixes))
	for _, prefix := range prefixes {
		prefix := prefix
		rules = append(rules, func(line string) bool {
			return cli.MatchesPrefix(line, prefix)
		})
	}
	return rules
}

func replacementPrefixes(path []string) []string {
	prefix := func(n int) []string {
		return []string{"set " + cli.NormalizeConfigPath(path[:n])}
	}
	if len(path) >= 3 && path[0] == "system" && path[1] == "host-name" {
		return prefix(2)
	}
	if len(path) >= 4 && path[0] == "system" && path[1] == "configuration-database" && path[2] == "max-configurations" {
		return prefix(3)
	}
	if len(path) >= 5 && path[0] == "system" && path[1] == "services" && path[2] == "web-ui" {
		switch path[3] {
		case "enabled", "listen-address", "port":
			return prefix(4)
		}
	}
	if len(path) >= 5 && path[0] == "system" && path[1] == "services" && path[2] == "prometheus" {
		switch path[3] {
		case "enabled", "listen-address", "port":
			return prefix(4)
		}
	}
	if len(path) >= 6 && path[0] == "system" && path[1] == "services" && path[2] == "netconf" && path[3] == "ssh" {
		switch path[4] {
		case "listen-address", "port":
			return prefix(5)
		}
	}
	if len(path) >= 6 && path[0] == "system" && path[1] == "login" && path[2] == "user" {
		switch path[4] {
		case "class":
			return prefix(5)
		case "authentication":
			if path[5] == "encrypted-password" {
				return prefix(6)
			}
			// A user has one public key, whatever its type.
			var keys []string
			for _, statement := range []string{"ssh-ed25519", "ssh-ecdsa", "ssh-rsa", "ssh-dsa"} {
				keys = append(keys, "set "+cli.NormalizeConfigPath(append(path[:5:5], statement)))
			}
			return keys
		}
	}
	if len(path) >= 3 && path[0] == "snmp" {
		switch path[1] {
		case "listen-address", "port", "community":
			return prefix(2)
		}
	}
	if len(path) >= 4 && path[0] == "chassis" && path[1] == "cluster" {
		switch path[2] {
		case "enabled":
			return prefix(3)
		case "node":
			if len(path) >= 5 {
				switch path[4] {
				case "address", "priority":
					return prefix(5)
				}
			}
		case "sync":
			if len(path) >= 6 && path[3] == "etcd" && path[4] == "endpoint" {
				return nil
			}
		}
	}
	if len(path) >= 4 && path[0] == "interfaces" && path[2] == "description" {
		return prefix(3)
	}
	if len(path) == 9 && path[0] == "interfaces" && path[6] == "filter" {
		return prefix(8)
	}
	if len(path) == 6 && path[0] == "interfaces" && path[4] == "vlan-id" {
		return prefix(5)
	}
	if len(path) == 5 && path[0] == "interfaces" && (path[2] == "gigether-options" || path[2] == "aggregated-ether-options") {
		return prefix(4)
	}
	if len(path) >= 3 && path[0] == "routing-options" {
		switch path[1] {
		case "router-id", "autonomous-system":
			return prefix(2)
		case "static":
			if len(path) >= 6 && path[2] == "route" {
				switch path[4] {
				case "next-hop", "preference":
					return prefix(5)
				case "bfd-liveness-detection":
					if len(path) >= 7 {
						return prefix(6)
					}
				}
			}
		}
	}
	if len(path) >= 4 && path[0] == "protocols" {
		switch path[1] {
		case "bfd":
			if len(path) >= 5 {
				switch path[2] {
				case "profile":
					switch path[4] {
					case "receive-interval", "transmit-interval", "detect-multiplier", "echo-mode", "passive-mode":
						return prefix(5)
					}
				case "peer":
					switch path[4] {
					case "local-address", "interface", "profile", "multihop", "shutdown", "detect-multiplier", "receive-interval", "transmit-interval":
						return prefix(5)
					}
				}
			}
		case "segment-routing":
			switch path[2] {
			case "locator":
				return prefix(3)
			case "local-sid", "local-label", "policy", "steering":
				return prefix(4)
			}
		case "isis":
			switch path[2] {
			case "net":
				return prefix(3)
			case "interface":
				return prefix(4)
			}
		case "ldp":
			if path[2] == "transport-address" {
				return prefix(3)
			}
		case "mpls":
			return nil
		case "vrrp":
			if len(path) >= 5 && path[2] == "group" {
				switch path[4] {
				case "interface", "virtual-address", "priority", "advertisement-interval-ms", "preempt":
					return prefix(5)
				}
			}
		case "ospf", "ospf3":
			if path[2] == "router-id" {
				return prefix(3)
			}
			if len(path) >= 7 && path[2] == "area" && path[4] == "interface" {
				switch path[6] {
				case "passive", "metric", "priority", "bfd-liveness-detection":
					return prefix(7)
				}
			}
		case "bgp":
			if len(path) >= 3 && (path[2] == "rpki-cache" || path[2] == "flowspec") {
				return prefix(3)
			}
			if len(path) >= 5 && path[2] == "group" {
				switch path[4] {
				case "type", "import", "export":
					return prefix(5)
				case "neighbor":
					if len(path) >= 8 {
						switch path[6] {
						case "peer-as", "description", "local-address", "bfd-liveness-detection":
							return prefix(7)
						}
					}
				}
			}
		}
	}
	if len(path) >= 3 && path[0] == "routing-instances" {
		switch path[2] {
		case "instance-type", "route-distinguisher", "vrf-target":
			return prefix(3)
		case "interface", "vrf-import", "vrf-export":
			return nil
		}
	}
	if len(path) >= 4 && path[0] == "forwarding-options" && (path[1] == "nat44" || path[1] == "nat64") && path[2] != "pool-address" {
		return prefix(3)
	}
	if len(path) >= 4 && path[0] == "forwarding-options" && path[1] == "ipfix" {
		if path[2] == "interface" {
			return prefix(4)
		}
		return prefix(3)
	}
	if len(path) >= 4 && path[0] == "class-of-service" {
		switch path[1] {
		case "forwarding-classes":
			if len(path) >= 5 && path[2] == "class" && path[4] == "queue-num" {
				return prefix(5)
			}
		case "traffic-control-profiles":
			if len(path) >= 4 {
				switch path[3] {
				case "shaping-rate", "scheduler-map", "policing-rate", "burst-size", "mark-dscp", "priority-dscp", "priority-rate", "default-rate":
					return prefix(4)
				}
			}
		case "interfaces":
			if len(path) >= 4 && path[3] == "output-traffic-control-profile" {
				return prefix(4)
			}
		}
	}
	if len(path) >= 7 && path[0] == "policy-options" && path[1] == "policy-statement" && path[3] == "term" {
		if path[5] == "from" {
			if len(path) >= 8 {
				switch path[6] {
				case "protocol", "neighbor", "as-path", "validation-state":
					return prefix(7)
				}
			}
		}
		if path[5] == "then" {
			switch path[6] {
			case "local-preference", "community":
				return prefix(7)
			case "accept", "reject":
				base := "set " + cli.NormalizeConfigPath(path[:6])
				return []string{base + " accept", base + " reject"}
			}
		}
	}
	if len(path) >= 4 && path[0] == "security" && path[1] == "rate-limit" {
		switch path[2] {
		case "per-ip", "per-user":
			return prefix(3)
		}
	}
	return nil
}

func normalizeConfigLines(text string) []string {
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		lines = append(lines, line)
	}
	return lines
}

// ConfigurationDiff compares two already-redacted set-command listings.
func ConfigurationDiff(oldText, newText string) string {
	oldSet := make(map[string]struct{})
	for _, line := range normalizeConfigLines(oldText) {
		oldSet[line] = struct{}{}
	}
	newSet := make(map[string]struct{})
	for _, line := range normalizeConfigLines(newText) {
		newSet[line] = struct{}{}
	}
	var out []string
	for line := range oldSet {
		if _, ok := newSet[line]; !ok {
			out = append(out, "- "+line)
		}
	}
	for line := range newSet {
		if _, ok := oldSet[line]; !ok {
			out = append(out, "+ "+line)
		}
	}
	sort.Strings(out)
	return strings.Join(out, "\n")
}

// ConfigTextParserFunc parses set-command text into the canonical config model.
type ConfigTextParserFunc func(text string) (*model.RouterConfig, error)

// ConfigTextParser is a deprecated fallback hook for parsing set-command text.
// Set at initialization to break circular dependency with pkg/config.
var ConfigTextParser ConfigTextParserFunc

func (s *Server) parseConfigText(text string) (*model.RouterConfig, error) {
	if s != nil && s.configParser != nil {
		return s.configParser(text)
	}
	return parseConfigText(text)
}

// parseConfigText parses set-command text into the new config model.
func parseConfigText(text string) (*model.RouterConfig, error) {
	if ConfigTextParser != nil {
		return ConfigTextParser(text)
	}
	return nil, fmt.Errorf("config text parser not initialized")
}

// --- Session Management ---

const defaultSessionTTL = 30 * time.Minute

// Session represents an active configuration session.
type Session struct {
	mu                   sync.RWMutex
	owner                *sessionConnection
	ID                   string
	User                 string
	HasLock              bool
	CandidateText        string
	CandidateBaseVersion uint64
	CandidateBaseHash    [32]byte
	CandidateBaseSet     bool
	CreatedAt            time.Time
	LastActiveAt         time.Time
}

// SessionManager manages active sessions with exclusive locking.
type SessionManager struct {
	mu       sync.Mutex
	sessions map[string]*Session
	lockHeld string // session ID holding the candidate lock
	ttl      time.Duration
	now      func() time.Time
}

// NewSessionManager creates a new session manager.
func NewSessionManager() *SessionManager {
	return newSessionManager(defaultSessionTTL, time.Now)
}

func newSessionManager(ttl time.Duration, now func() time.Time) *SessionManager {
	if now == nil {
		now = time.Now
	}
	return &SessionManager{
		sessions: make(map[string]*Session),
		ttl:      ttl,
		now:      now,
	}
}

// Create creates a new session.
func (m *SessionManager) Create(user string) (string, error) {
	return m.create(user, nil)
}

func (m *SessionManager) create(user string, owner *sessionConnection) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if owner != nil && owner.closed {
		return "", context.Canceled
	}
	now := m.now()
	m.expireLocked(now)
	id := uuid.New().String()
	m.sessions[id] = &Session{
		owner:        owner,
		ID:           id,
		User:         user,
		CreatedAt:    now,
		LastActiveAt: now,
	}
	return id, nil
}

// Get retrieves an existing session.
func (m *SessionManager) Get(id string) (*Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := m.now()
	m.expireLocked(now)
	s, ok := m.sessions[id]
	if !ok {
		return nil, newSessionNotFoundErrorf("session %s not found", id)
	}
	s.LastActiveAt = now
	return s, nil
}

// Close closes a session and releases any held lock.
func (m *SessionManager) Close(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := m.now()
	m.expireLocked(now)
	s, ok := m.sessions[id]
	if !ok {
		return newSessionNotFoundErrorf("session %s not found", id)
	}
	m.closeLocked(id, s)
	return nil
}

func (m *SessionManager) closeLocked(id string, s *Session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.HasLock = false
	if m.lockHeld == id {
		m.lockHeld = ""
	}
	delete(m.sessions, id)
}

// AcquireLock acquires the exclusive candidate lock for a session.
func (m *SessionManager) AcquireLock(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := m.now()
	m.expireLocked(now)
	s, ok := m.sessions[id]
	if !ok {
		return newSessionNotFoundErrorf("session %s not found", id)
	}
	if m.lockHeld != "" && m.lockHeld != id {
		return newCandidateConflictErrorf("candidate lock held by session %s", m.lockHeld)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.HasLock = true
	s.LastActiveAt = now
	m.lockHeld = id
	return nil
}

// ReleaseLock releases the candidate lock.
func (m *SessionManager) ReleaseLock(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := m.now()
	m.expireLocked(now)
	s, ok := m.sessions[id]
	if !ok {
		return newSessionNotFoundErrorf("session %s not found", id)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.HasLock {
		return newCandidateConflictErrorf("session %s does not hold the candidate lock", id)
	}
	s.HasLock = false
	s.LastActiveAt = now
	m.lockHeld = ""
	return nil
}

func (m *SessionManager) expireLocked(now time.Time) {
	if m.ttl <= 0 {
		return
	}
	for id, session := range m.sessions {
		lastActive := session.LastActiveAt
		if lastActive.IsZero() {
			lastActive = session.CreatedAt
		}
		if !lastActive.IsZero() && now.Sub(lastActive) <= m.ttl {
			continue
		}
		m.closeLocked(id, session)
	}
}
