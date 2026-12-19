package datastore

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// Commit promotes the candidate configuration to running configuration.
// This operation is atomic within the database, but VPP/FRR application
// happens outside the transaction (see docs/datastore-design.md for details).
func (ds *sqliteDatastore) Commit(ctx context.Context, req *CommitRequest) (string, error) {
	if err := validateCommitRequest(req); err != nil {
		return "", err
	}

	// Generate commit ID
	commitID := uuid.New().String()
	now := time.Now()

	// Execute commit transaction
	err := ds.withTx(ctx, false, func(tx *sql.Tx) error {
		if err := rejectPending(ctx, tx); err != nil {
			return err
		}
		if req.ConfirmMinutes != 0 {
			if req.ConfirmMinutes > 65535 || req.KeepLock || ds.dbPath == ":memory:" {
				return NewError(ErrCodeValidation, "invalid confirmed commit options", nil)
			}
			if err := armConfirmation(ctx, tx, commitID, now, req.ConfirmMinutes); err != nil {
				return err
			}
		}
		// 0. Verify the session holds a valid (non-expired) candidate lock (enforces exclusive access)
		var lockSessionID string
		var expiresAt sqliteUnixTime
		err := tx.QueryRowContext(ctx, `
					SELECT session_id, expires_at FROM config_locks WHERE target = ?
				`, LockTargetCandidate).Scan(&lockSessionID, &expiresAt)

		if err == sql.ErrNoRows {
			return NewError(ErrCodeConflict,
				"cannot commit: no config lock held (lock must be acquired before commit)", nil)
		}
		if err != nil {
			return NewError(ErrCodeInternal, "failed to check lock ownership", err)
		}

		// Check if lock has expired
		if now.Unix() > expiresAt.Unix() {
			return NewError(ErrCodeConflict,
				"cannot commit: config lock has expired (re-acquire lock before commit)", nil)
		}

		if lockSessionID != req.SessionID {
			return NewError(ErrCodeConflict,
				fmt.Sprintf("cannot commit: config lock is held by another session (%s)", lockSessionID), nil)
		}

		var candidate CandidateConfig
		err = tx.QueryRowContext(ctx, `
				SELECT config_text, created_at, updated_at
				FROM candidate_configs
				WHERE session_id = ?
			`, req.SessionID).Scan(&candidate.ConfigText, &candidate.CreatedAt, &candidate.UpdatedAt)
		if err == sql.ErrNoRows {
			return NewError(ErrCodeNotFound, "no candidate configuration found for session", nil)
		}
		if err != nil {
			return NewError(ErrCodeInternal, "failed to get candidate config", err)
		}
		candidate.SessionID = req.SessionID

		// 1. Update all running_config rows to is_current = 0
		_, err = tx.ExecContext(ctx, `
			UPDATE running_config SET is_current = 0 WHERE is_current = 1
		`)
		if err != nil {
			return NewError(ErrCodeInternal, "failed to update running config flags", err)
		}

		// 2. Insert new running config with is_current = 1
		_, err = tx.ExecContext(ctx, `
			INSERT INTO running_config (commit_id, config_text, timestamp, is_current)
			VALUES (?, ?, ?, 1)
		`, commitID, candidate.ConfigText, now)
		if err != nil {
			return NewError(ErrCodeInternal, "failed to insert new running config", err)
		}

		// 3. Insert commit history
		_, err = tx.ExecContext(ctx, `
			INSERT INTO commit_history (commit_id, user, timestamp, message, config_text, is_rollback, source_ip)
			VALUES (?, ?, ?, ?, ?, 0, ?)
		`, commitID, req.User, now, req.Message, candidate.ConfigText, req.SourceIP)
		if err != nil {
			return NewError(ErrCodeInternal, "failed to insert commit history", err)
		}

		// 4. Delete candidate config
		_, err = tx.ExecContext(ctx, `
			DELETE FROM candidate_configs WHERE session_id = ?
		`, req.SessionID)
		if err != nil {
			return NewError(ErrCodeInternal, "failed to delete candidate config", err)
		}

		// 5. Release candidate lock (if held by this session)
		// Note: Only release candidate lock, not running lock (if any)
		if !req.KeepLock {
			_, err = tx.ExecContext(ctx, `
				DELETE FROM config_locks WHERE target = ? AND session_id = ?
			`, LockTargetCandidate, req.SessionID)
			if err != nil {
				return NewError(ErrCodeInternal, "failed to release lock", err)
			}
		}

		// 6. Log audit event
		_, err = tx.ExecContext(ctx, `
			INSERT INTO audit_log (user, session_id, source_ip, correlation_id, action, result, details)
			VALUES (?, ?, ?, ?, 'commit', 'success', ?)
		`, req.User, req.SessionID, req.SourceIP, req.CorrelationID, fmt.Sprintf("commit_id: %s", commitID))
		if err != nil {
			return NewError(ErrCodeInternal, "failed to log audit event", err)
		}

		return nil
	})

	if err != nil {
		return "", err
	}

	return commitID, nil
}

// Rollback rolls back to a previous commit.
func (ds *sqliteDatastore) Rollback(ctx context.Context, req *RollbackRequest) (string, error) {
	return ds.rollback(ctx, req, "")
}

func (ds *sqliteDatastore) rollback(ctx context.Context, req *RollbackRequest, expiredID string) (string, error) {
	if err := validateRollbackRequest(req); err != nil {
		return "", err
	}

	// Generate new commit ID for the rollback commit
	newCommitID := uuid.New().String()
	now := time.Now()

	// Load target commit
	targetCommit, err := ds.GetCommit(ctx, req.CommitID)
	if err != nil {
		return "", err // Already wrapped by GetCommit
	}

	// Execute rollback transaction
	err = ds.withTx(ctx, false, func(tx *sql.Tx) error {
		if expiredID != "" {
			if err := finishConfirmation(ctx, tx, expiredID, req.CommitID); err != nil {
				return err
			}
			// Reserve the candidate lock in this transaction only. Regular
			// writers cannot acquire one while confirmation is outstanding.
			_, err := tx.ExecContext(ctx, `INSERT INTO config_locks(target,session_id,user,acquired_at,expires_at,last_activity)
				VALUES ('candidate',?,?,?, ?,?)`, req.SessionID, req.User, now.Unix(), now.Unix()+60, now.Unix())
			if err != nil {
				return err
			}
		} else if err := rejectPending(ctx, tx); err != nil {
			return err
		}
		// 0. Verify the session holds a valid candidate lock, same as commit.
		if req.SessionID == "" {
			return NewError(ErrCodeConflict,
				"cannot rollback: no config lock held (lock must be acquired before rollback)", nil)
		}

		var lockSessionID string
		var expiresAt sqliteUnixTime
		err := tx.QueryRowContext(ctx, `
					SELECT session_id, expires_at FROM config_locks WHERE target = ?
				`, LockTargetCandidate).Scan(&lockSessionID, &expiresAt)

		if err == sql.ErrNoRows {
			return NewError(ErrCodeConflict,
				"cannot rollback: no config lock held (lock must be acquired before rollback)", nil)
		}
		if err != nil {
			return NewError(ErrCodeInternal, "failed to check lock ownership", err)
		}
		if now.Unix() > expiresAt.Unix() {
			return NewError(ErrCodeConflict,
				"cannot rollback: config lock has expired (re-acquire lock before rollback)", nil)
		}
		if lockSessionID != req.SessionID {
			return NewError(ErrCodeConflict,
				fmt.Sprintf("cannot rollback: config lock is held by another session (%s)", lockSessionID), nil)
		}

		// 1. Update all running_config rows to is_current = 0
		_, err = tx.ExecContext(ctx, `
			UPDATE running_config SET is_current = 0 WHERE is_current = 1
		`)
		if err != nil {
			return NewError(ErrCodeInternal, "failed to update running config flags", err)
		}

		// 2. Insert new running config with target commit's config_text
		_, err = tx.ExecContext(ctx, `
			INSERT INTO running_config (commit_id, config_text, timestamp, is_current)
			VALUES (?, ?, ?, 1)
		`, newCommitID, targetCommit.ConfigText, now)
		if err != nil {
			return NewError(ErrCodeInternal, "failed to insert rollback running config", err)
		}

		// 3. Insert commit history with is_rollback = 1
		message := req.Message
		if message == "" {
			message = fmt.Sprintf("rollback to commit %s", req.CommitID)
		}

		_, err = tx.ExecContext(ctx, `
			INSERT INTO commit_history (commit_id, user, timestamp, message, config_text, is_rollback, source_ip)
			VALUES (?, ?, ?, ?, ?, 1, ?)
		`, newCommitID, req.User, now, message, targetCommit.ConfigText, req.SourceIP)
		if err != nil {
			return NewError(ErrCodeInternal, "failed to insert rollback history", err)
		}

		// 4. Release candidate lock.
		_, err = tx.ExecContext(ctx, `
			DELETE FROM config_locks WHERE target = ? AND session_id = ?
		`, LockTargetCandidate, req.SessionID)
		if err != nil {
			return NewError(ErrCodeInternal, "failed to release lock", err)
		}

		// 5. Log audit event
		_, err = tx.ExecContext(ctx, `
			INSERT INTO audit_log (user, session_id, source_ip, correlation_id, action, result, details)
			VALUES (?, ?, ?, ?, 'rollback', 'success', ?)
		`, req.User, req.SessionID, req.SourceIP, req.CorrelationID, fmt.Sprintf("new_commit_id: %s, target_commit_id: %s", newCommitID, req.CommitID))
		if err != nil {
			return NewError(ErrCodeInternal, "failed to log audit event", err)
		}

		return nil
	})

	if err != nil {
		return "", err
	}

	return newCommitID, nil
}

// CountCommitHistory returns the number of commit history entries.
func (ds *sqliteDatastore) CountCommitHistory(ctx context.Context) (uint64, error) {
	var count uint64
	err := ds.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM commit_history`).Scan(&count)
	if err != nil {
		return 0, NewError(ErrCodeInternal, "failed to count commit history", err)
	}
	return count, nil
}

// ListCommitHistory retrieves commit history with optional filtering.
func (ds *sqliteDatastore) ListCommitHistory(ctx context.Context, opts *HistoryOptions) ([]*CommitHistoryEntry, error) {
	normalizedOpts := normalizeHistoryOptions(opts)
	opts = &normalizedOpts

	// Build query with filters
	query := `
		SELECT commit_id, user, timestamp, message, config_text, is_rollback, source_ip
		FROM commit_history
		WHERE 1=1
	`
	args := []interface{}{}

	if !opts.StartTime.IsZero() {
		query += " AND timestamp >= ?"
		args = append(args, opts.StartTime)
	}

	if !opts.EndTime.IsZero() {
		query += " AND timestamp <= ?"
		args = append(args, opts.EndTime)
	}

	if opts.User != "" {
		query += " AND user = ?"
		args = append(args, opts.User)
	}

	if opts.ExcludeRollbacks {
		query += " AND is_rollback = 0"
	}

	// Order by timestamp descending (newest first)
	query += " ORDER BY timestamp DESC"

	// Apply limit and offset
	query += " LIMIT ?"
	args = append(args, opts.Limit)

	if opts.Offset > 0 {
		query += " OFFSET ?"
		args = append(args, opts.Offset)
	}

	// Execute query
	rows, err := ds.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, NewError(ErrCodeInternal, "failed to query commit history", err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			_ = err
		}
	}()

	// Scan results
	var entries []*CommitHistoryEntry
	for rows.Next() {
		var entry CommitHistoryEntry
		var message sql.NullString
		var sourceIP sql.NullString

		err := rows.Scan(
			&entry.CommitID,
			&entry.User,
			&entry.Timestamp,
			&message,
			&entry.ConfigText,
			&entry.IsRollback,
			&sourceIP,
		)
		if err != nil {
			return nil, NewError(ErrCodeInternal, "failed to scan commit history row", err)
		}

		if message.Valid {
			entry.Message = message.String
		}
		if sourceIP.Valid {
			entry.SourceIP = sourceIP.String
		}

		entries = append(entries, &entry)
	}

	if err := rows.Err(); err != nil {
		return nil, NewError(ErrCodeInternal, "error iterating commit history", err)
	}

	return entries, nil
}

// GetCommit retrieves a specific commit by ID.
func (ds *sqliteDatastore) GetCommit(ctx context.Context, commitID string) (*CommitHistoryEntry, error) {
	var entry CommitHistoryEntry
	var message sql.NullString
	var sourceIP sql.NullString

	err := ds.db.QueryRowContext(ctx, `
		SELECT commit_id, user, timestamp, message, config_text, is_rollback, source_ip
		FROM commit_history
		WHERE commit_id = ?
	`, commitID).Scan(
		&entry.CommitID,
		&entry.User,
		&entry.Timestamp,
		&message,
		&entry.ConfigText,
		&entry.IsRollback,
		&sourceIP,
	)

	if err == sql.ErrNoRows {
		return nil, NewError(ErrCodeNotFound, "commit not found", nil)
	}
	if err != nil {
		return nil, NewError(ErrCodeInternal, "failed to get commit", err)
	}

	if message.Valid {
		entry.Message = message.String
	}
	if sourceIP.Valid {
		entry.SourceIP = sourceIP.String
	}

	return &entry, nil
}
