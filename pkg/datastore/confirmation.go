package datastore

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// The daemon owns one durable rollback candidate in schema 2. Ordinary
// candidates are ephemeral; only this reserved slot survives startup cleanup.
// No configuration secrets are duplicated: both IDs refer to commit_history.
const confirmationSlot = "arca:pending-confirmation:v1"

type PendingCommit struct {
	CommitID   string
	PreviousID string
	Deadline   time.Time
}

type ConfirmationStore interface {
	ConfirmationSupported() bool
	PendingConfirmation(context.Context) (*PendingCommit, error)
	Confirm(context.Context, string, string) error
	Expire(context.Context, PendingCommit) error
}

func (ds *sqliteDatastore) ConfirmationSupported() bool { return ds.dbPath != ":memory:" }

type sqliteRowQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (ds *sqliteDatastore) pendingConfirmation(ctx context.Context, q sqliteRowQuery) (*PendingCommit, error) {
	if ds.v3 {
		var p PendingCommit
		var ns int64
		var valid bool
		err := q.QueryRowContext(ctx, `SELECT p.commit_id, p.previous_id, p.deadline_ns,
			(r.commit_id IS NOT NULL AND prev.seq=(SELECT max(seq) FROM commit_history WHERE seq<cur.seq))
			FROM pending_confirmation p
			LEFT JOIN running_config r ON r.id=1 AND r.commit_id=p.commit_id
			LEFT JOIN commit_history cur ON cur.commit_id=p.commit_id
			LEFT JOIN commit_history prev ON prev.commit_id=p.previous_id`).Scan(&p.CommitID, &p.PreviousID, &ns, &valid)
		if err == sql.ErrNoRows {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read pending confirmation: %w", err)
		}
		if !valid || ns <= 0 {
			return nil, fmt.Errorf("invalid pending confirmation record")
		}
		p.Deadline = time.Unix(0, ns).UTC()
		return &p, nil
	}
	var raw string
	err := q.QueryRowContext(ctx, "SELECT config_text FROM candidate_configs WHERE session_id=?", confirmationSlot).Scan(&raw)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodePending(raw)
}

func decodePending(raw string) (*PendingCommit, error) {
	var p PendingCommit
	if json.Unmarshal([]byte(raw), &p) != nil || p.CommitID == "" || p.PreviousID == "" || p.Deadline.IsZero() {
		return nil, fmt.Errorf("invalid pending confirmation record")
	}
	return &p, nil
}

func (ds *sqliteDatastore) PendingConfirmation(ctx context.Context) (*PendingCommit, error) {
	return ds.pendingConfirmation(ctx, ds.db)
}

func (ds *sqliteDatastore) rejectPending(ctx context.Context, tx *sql.Tx) error {
	p, err := ds.pendingConfirmation(ctx, tx)
	if err != nil {
		return err
	}
	if p != nil {
		return NewError(ErrCodeConflict, "commit awaiting confirmation", nil)
	}
	return nil
}

func (ds *sqliteDatastore) armConfirmation(ctx context.Context, tx *sql.Tx, id string, now time.Time, minutes uint32) error {
	p := PendingCommit{CommitID: id, Deadline: now.Add(time.Duration(minutes) * time.Minute).UTC()}
	if ds.v3 {
		if err := tx.QueryRowContext(ctx, `SELECT commit_id FROM running_config WHERE id=1`).Scan(&p.PreviousID); err != nil {
			return fmt.Errorf("confirmed commit requires an archived running configuration: %w", err)
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO pending_confirmation(id,commit_id,previous_id,deadline_ns)
			VALUES (1,?,?,?)`, id, p.PreviousID, p.Deadline.UnixNano())
		return err
	}
	if err := tx.QueryRowContext(ctx, `SELECT r.commit_id FROM running_config r JOIN commit_history h ON h.commit_id=r.commit_id WHERE r.is_current=1`).Scan(&p.PreviousID); err != nil {
		return fmt.Errorf("confirmed commit requires an archived running configuration: %w", err)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO candidate_configs(session_id,config_text) VALUES (?,?)", confirmationSlot, string(raw))
	return err
}

// The pending ID, deadline, current running ID and rollback target must
// agree in the same transaction that confirms or reverts the commit.
func (ds *sqliteDatastore) finishConfirmation(ctx context.Context, tx *sql.Tx, id, rollbackTarget string) error {
	p, err := ds.pendingConfirmation(ctx, tx)
	if err != nil {
		return err
	}
	if p == nil || id != p.CommitID || (rollbackTarget != "" && rollbackTarget != p.PreviousID) ||
		(time.Now().Before(p.Deadline) != (rollbackTarget == "")) {
		return NewError(ErrCodeConflict, "confirmation no longer applicable", nil)
	}
	var result sql.Result
	if ds.v3 {
		// pendingConfirmation already checked the running ID in this transaction.
		result, err = tx.ExecContext(ctx, `DELETE FROM pending_confirmation WHERE id=1 AND commit_id=?`, id)
	} else {
		result, err = tx.ExecContext(ctx, `DELETE FROM candidate_configs WHERE session_id=? AND EXISTS
			(SELECT 1 FROM running_config WHERE is_current=1 AND commit_id=?)`, confirmationSlot, id)
	}
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return NewError(ErrCodeConflict, "running commit changed", nil)
	}
	return nil
}

func (ds *sqliteDatastore) Confirm(ctx context.Context, id, user string) error {
	err := ds.withTx(ctx, false, func(tx *sql.Tx) error {
		if err := ds.finishConfirmation(ctx, tx, id, ""); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO audit_log(user,action,result,details) VALUES (?,'confirm','success',?)`, user, "commit_id: "+id)
		return err
	})
	if err == nil {
		ds.notifyHistoryGC()
	}
	return err
}

func (ds *sqliteDatastore) Expire(ctx context.Context, p PendingCommit) error {
	if p.CommitID == "" || p.PreviousID == "" {
		return fmt.Errorf("missing confirmation IDs")
	}
	_, err := ds.rollback(ctx, &RollbackRequest{SessionID: confirmationSlot, CommitID: p.PreviousID, User: "system", Message: "confirmation timed out: " + p.CommitID}, p.CommitID)
	return err
}
