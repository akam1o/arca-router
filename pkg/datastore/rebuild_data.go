package datastore

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"time"
)

func integrityCheck(ctx context.Context, q sqliteRowQuery) error {
	var status string
	if err := q.QueryRowContext(ctx, "PRAGMA integrity_check(1)").Scan(&status); err != nil {
		return err
	}
	if status != "ok" {
		return fmt.Errorf("SQLite integrity check failed")
	}
	return nil
}

// Compare against the actual embedded migrations, including constraints,
// indexes and unexpected objects. Do not guess how to migrate custom DDL.
func validateLegacy(ctx context.Context, q sqliteRowQuery) (int, error) {
	if err := integrityCheck(ctx, q); err != nil {
		return 0, err
	}
	var version int
	if err := q.QueryRowContext(ctx, "SELECT max(version) FROM schema_version").Scan(&version); err != nil {
		return 0, err
	}
	if version != 1 && version != 2 {
		return 0, fmt.Errorf("unsupported SQLite rebuild source version %d", version)
	}
	ref, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		return 0, err
	}
	defer func() { _ = ref.Close() }()
	ref.SetMaxOpenConns(1)
	const ddl = `SELECT group_concat(sql, char(0)) FROM
		(SELECT sql FROM sqlite_schema WHERE name NOT GLOB 'sqlite_*' ORDER BY type,name)`
	var actual, expected string
	if err := q.QueryRowContext(ctx, ddl).Scan(&actual); err != nil {
		return 0, err
	}
	for i, file := range []string{"migrations/001_init.sql", "migrations/002_target_based_locks.sql"} {
		body, err := migrationsFS.ReadFile(file)
		if err != nil {
			return 0, err
		}
		if _, err := ref.ExecContext(ctx, string(body)); err != nil {
			return 0, err
		}
		if err := ref.QueryRowContext(ctx, ddl).Scan(&expected); err != nil {
			return 0, err
		}
		// A known historical v1 DB may already have the exact v2 lock
		// layout. Repair only its private working copy.
		if i+1 >= version && actual == expected {
			break
		}
	}
	if actual != expected {
		return 0, fmt.Errorf("unrecognized SQLite source layout")
	}
	var valid bool
	err = q.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM schema_version)=? AND (SELECT min(version) FROM schema_version)=1
		AND (SELECT count(*) FROM running_config)=(SELECT count(*) FROM commit_history)
		AND NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name IN ('running_config','audit_log')
			AND (typeof(seq)!='integer' OR seq<0))
		AND COALESCE((SELECT seq FROM sqlite_sequence WHERE name='running_config'),0)
			>= COALESCE((SELECT max(id) FROM running_config),0)
		AND COALESCE((SELECT seq FROM sqlite_sequence WHERE name='audit_log'),0)
			>= COALESCE((SELECT max(id) FROM audit_log),0)
		AND NOT EXISTS (
			SELECT 1 FROM running_config r LEFT JOIN commit_history h USING(commit_id)
			WHERE r.id<=0 OR r.commit_id='' OR h.commit_id IS NULL
				OR r.config_text IS NOT h.config_text OR r.timestamp IS NOT h.timestamp
				OR r.is_current != (r.id=(SELECT max(id) FROM running_config))
				OR h.is_rollback NOT IN (0,1))`, version).Scan(&valid)
	if err != nil {
		return 0, err
	}
	if !valid {
		return 0, fmt.Errorf("inconsistent SQLite source history")
	}
	p, err := (&sqliteDatastore{}).pendingConfirmation(ctx, q)
	if err != nil {
		return 0, err
	}
	if p != nil {
		err = q.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM running_config WHERE is_current=1 AND commit_id=?
			AND ?=(SELECT commit_id FROM running_config ORDER BY id DESC LIMIT 1 OFFSET 1))`,
			p.CommitID, p.PreviousID).Scan(&valid)
		if err != nil {
			return 0, err
		}
		if !valid || p.Deadline.UnixNano() <= 0 || !time.Unix(0, p.Deadline.UnixNano()).Equal(p.Deadline) {
			return 0, fmt.Errorf("inconsistent pending confirmation")
		}
	}
	return version, nil
}

func verifySnapshot(ctx context.Context, path string, want int) error {
	if err := noSidecars(path); err != nil {
		return err
	}
	db, err := sql.Open("sqlite3", sqliteFileURI(path)+"?immutable=1&mode=ro")
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	got, err := validateLegacy(ctx, db)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("unexpected backup schema %d", got)
	}
	return nil
}

func upgradePrivateCopy(ctx context.Context, path string) error {
	db, err := sql.Open("sqlite3", sqliteFileURI(path)+"?mode=rw&_synchronous=FULL")
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	body, err := migrationsFS.ReadFile("migrations/002_target_based_locks.sql")
	if err != nil {
		return err
	}
	manager := sqliteMigrationManager{db: db, dbPath: path}
	repaired, err := manager.repairTargetLockMigrationVersion(1)
	if err != nil {
		return err
	}
	if !repaired {
		if _, err := db.ExecContext(ctx, "BEGIN IMMEDIATE;\n"+string(body)+"\nCOMMIT;"); err != nil {
			return err
		}
	}
	if err := truncateWAL(ctx, db); err != nil {
		return err
	}
	if err := db.Close(); err != nil {
		return err
	}
	return verifySnapshot(ctx, path, 2)
}

func buildV3(ctx context.Context, input, target string, step func(string) error) error {
	f, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_RDWR, secureSQLiteFilePerms)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	db, err := sql.Open("sqlite3", sqliteFileURI(target)+"?mode=rw&_auto_vacuum=incremental&_journal_mode=WAL&_synchronous=FULL&_foreign_keys=on&_txlock=immediate")
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, "ATTACH DATABASE ? AS old", sqliteFileURI(input)+"?mode=ro&immutable=1"); err != nil {
		return err
	}
	ds := &sqliteDatastore{v3: true, db: db}
	if err := ds.withTx(ctx, false, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, schemaV3); err != nil {
			return err
		}
		// Copy in SQL to keep memory bounded even for large configurations.
		// Locks and ordinary candidates expire at the offline restart.
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO main.commit_history(seq,commit_id,user,timestamp,message,config_text,is_rollback,source_ip)
			SELECT r.id,h.commit_id,h.user,h.timestamp,h.message,h.config_text,h.is_rollback,h.source_ip
			FROM old.running_config r JOIN old.commit_history h USING(commit_id) ORDER BY r.id;
			INSERT INTO main.running_config SELECT 1,commit_id FROM old.running_config WHERE is_current=1;
			INSERT INTO main.audit_log SELECT * FROM old.audit_log;
			DELETE FROM main.sqlite_sequence WHERE name IN ('audit_log','commit_history');
			INSERT INTO main.sqlite_sequence(name,seq)
			SELECT CASE name WHEN 'running_config' THEN 'commit_history' ELSE name END,seq
			FROM old.sqlite_sequence WHERE name IN ('audit_log','running_config');`); err != nil {
			return err
		}
		if err := step("copy"); err != nil {
			return err
		}
		var raw string
		err := tx.QueryRowContext(ctx, "SELECT config_text FROM old.candidate_configs WHERE session_id=?", confirmationSlot).Scan(&raw)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		if err == nil {
			p, err := decodePending(raw)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO pending_confirmation VALUES(1,?,?,?)`,
				p.CommitID, p.PreviousID, p.Deadline.UnixNano()); err != nil {
				return err
			}
		}
		var valid bool
		if err := tx.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM main.commit_history)=(SELECT count(*) FROM old.commit_history)
			AND (SELECT count(*) FROM main.audit_log)=(SELECT count(*) FROM old.audit_log)
			AND NOT EXISTS (SELECT 1 FROM old.running_config r
				LEFT JOIN main.commit_history h ON h.seq=r.id
				WHERE h.commit_id IS NOT r.commit_id OR h.config_text IS NOT r.config_text)
			AND NOT EXISTS (SELECT 1 FROM old.audit_log a LEFT JOIN main.audit_log b ON b.id=a.id
				WHERE (a.id,a.timestamp,a.user,a.session_id,a.source_ip,a.correlation_id,a.action,a.result,a.error_code,a.details)
				IS NOT (b.id,b.timestamp,b.user,b.session_id,b.source_ip,b.correlation_id,b.action,b.result,b.error_code,b.details))`).Scan(&valid); err != nil {
			return err
		}
		if !valid {
			return fmt.Errorf("SQLite rebuild verification failed")
		}
		return nil
	}); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, "DETACH DATABASE old"); err != nil {
		return err
	}
	if err := truncateWAL(ctx, db); err != nil {
		return err
	}
	return db.Close()
}

func verifyV3(ctx context.Context, path string) error {
	if err := noSidecars(path); err != nil {
		return err
	}
	db, err := sql.Open("sqlite3", sqliteFileURI(path)+"?mode=rw&_synchronous=FULL&_foreign_keys=on&_txlock=immediate")
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	ds := &sqliteDatastore{db: db, v3: true}
	if err := ds.initializeV3(sqliteReopenV3); err != nil {
		return err
	}
	if err := integrityCheck(ctx, db); err != nil {
		return err
	}
	if err := db.Close(); err != nil {
		return err
	}
	return noSidecars(path)
}
