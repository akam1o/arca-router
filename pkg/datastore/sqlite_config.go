package datastore

import (
	"context"
	"database/sql"
	"time"

	pkgconfig "github.com/akam1o/arca-router/pkg/config"
)

// GetRunning retrieves the current running configuration.
func (ds *sqliteDatastore) GetRunning(ctx context.Context) (*RunningConfig, error) {
	running, _, err := ds.GetRunningWithVersion(ctx)
	return running, err
}

// GetRunningWithVersion reads the configuration and its durable version in
// one snapshot. In schema 2 every commit (including rollback) inserts a new
// AUTOINCREMENT row, so deleting older revisions cannot renumber the current one.
func (ds *sqliteDatastore) GetRunningWithVersion(ctx context.Context) (*RunningConfig, uint64, error) {
	var version int64
	var commitID, configText string
	var timestamp time.Time

	query := `
		SELECT id, commit_id, config_text, timestamp
		FROM running_config
		WHERE is_current = 1
	`
	if ds.v3 {
		// Only an empty store may return ErrCodeNotFound. A dangling pointer
		// or missing singleton produces NULLs and fails the non-null scan.
		query = `SELECT h.seq, h.commit_id, h.config_text, h.timestamp
			FROM (SELECT 1 AS id) seed
			LEFT JOIN running_config r ON r.id=seed.id
			LEFT JOIN commit_history h ON h.commit_id=r.commit_id
			WHERE r.id IS NOT NULL OR EXISTS (SELECT 1 FROM commit_history)
				OR EXISTS (SELECT 1 FROM pending_confirmation)`
	}
	err := ds.db.QueryRowContext(ctx, query).Scan(&version, &commitID, &configText, &timestamp)

	if err == sql.ErrNoRows {
		// No running config exists (first startup)
		return nil, 0, NewError(ErrCodeNotFound, "no running configuration found", nil)
	}
	if err != nil {
		return nil, 0, NewError(ErrCodeInternal, "failed to get running config", err)
	}
	if version <= 0 {
		return nil, 0, NewError(ErrCodeInternal, "invalid running configuration version", nil)
	}

	return &RunningConfig{
		CommitID:   commitID,
		ConfigText: configText,
		Timestamp:  timestamp,
	}, uint64(version), nil
}

// GetCandidate retrieves the candidate configuration for a session.
func (ds *sqliteDatastore) GetCandidate(ctx context.Context, sessionID string) (*CandidateConfig, error) {
	if sessionID == confirmationSlot {
		return nil, NewError(ErrCodeNotFound, "reserved session", nil)
	}
	var configText string
	var createdAt, updatedAt time.Time

	err := ds.db.QueryRowContext(ctx, `
		SELECT config_text, created_at, updated_at
		FROM candidate_configs
		WHERE session_id = ?
	`, sessionID).Scan(&configText, &createdAt, &updatedAt)

	if err == sql.ErrNoRows {
		// No candidate exists for this session
		return nil, NewError(ErrCodeNotFound, "no candidate configuration found for session", nil)
	}
	if err != nil {
		return nil, NewError(ErrCodeInternal, "failed to get candidate config", err)
	}

	return &CandidateConfig{
		SessionID:  sessionID,
		ConfigText: configText,
		CreatedAt:  createdAt,
		UpdatedAt:  updatedAt,
	}, nil
}

// SaveCandidate saves or updates the candidate configuration for a session.
func (ds *sqliteDatastore) SaveCandidate(ctx context.Context, sessionID string, configText string) error {
	if sessionID == confirmationSlot {
		return NewError(ErrCodeValidation, "reserved session", nil)
	}
	protectedText, err := pkgconfig.ProtectSecretsInSetCommands(configText)
	if err != nil {
		return NewError(ErrCodeValidation, "failed to protect sensitive candidate config values", err)
	}
	configText = protectedText

	return ds.withTx(ctx, false, func(tx *sql.Tx) error {
		now := time.Now()

		// Use INSERT OR REPLACE to handle both create and update
		_, err := tx.ExecContext(ctx, `
			INSERT INTO candidate_configs (session_id, config_text, created_at, updated_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(session_id) DO UPDATE SET
				config_text = excluded.config_text,
				updated_at = excluded.updated_at
		`, sessionID, configText, now, now)

		if err != nil {
			return NewError(ErrCodeInternal, "failed to save candidate config", err)
		}

		return nil
	})
}

// DeleteCandidate deletes the candidate configuration for a session.
func (ds *sqliteDatastore) DeleteCandidate(ctx context.Context, sessionID string) error {
	if sessionID == confirmationSlot {
		return NewError(ErrCodeValidation, "reserved session", nil)
	}
	return ds.withTx(ctx, false, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			DELETE FROM candidate_configs
			WHERE session_id = ?
		`, sessionID)

		if err != nil {
			return NewError(ErrCodeInternal, "failed to delete candidate config", err)
		}

		// Check if any rows were deleted
		rowsAffected, err := result.RowsAffected()
		if err != nil {
			return NewError(ErrCodeInternal, "failed to check delete result", err)
		}

		if rowsAffected == 0 {
			// No candidate existed, but this is not an error (idempotent delete)
			return nil
		}

		return nil
	})
}
