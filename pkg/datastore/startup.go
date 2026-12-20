package datastore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
)

// ErrSQLiteMigration requires operator review before another rebuild.
// Each attempt could otherwise publish another full backup.
var ErrSQLiteMigration = errors.New("SQLite migration failed")

// NewOwnedDatastore keeps the daemon's process lock across discovery,
// offline migration and normal operation. Close the store before the lock.
func NewOwnedDatastore(cfg *Config) (Datastore, *ProcessLock, error) {
	if cfg == nil || cfg.Backend != BackendSQLite {
		ds, err := NewDatastore(cfg)
		return ds, nil, err
	}
	if n := cfg.SQLiteMaxConfigurations; n != nil && (*n < 0 || *n > 10000) {
		return nil, nil, fmt.Errorf("invalid SQLite history limit")
	}
	lock, err := AcquireSQLiteProcessLock(cfg.SQLitePath)
	if err != nil {
		return nil, nil, fmt.Errorf("acquire datastore process lock: %w", err)
	}
	ds, err := openOwnedSQLite(*cfg)
	if err != nil {
		_ = lock.Close()
		return nil, nil, err
	}
	return ds, lock, nil
}

// NewSQLiteDatastore serializes startup. Long-lived daemon owners use
// NewOwnedDatastore to retain the lock after startup.
func NewSQLiteDatastore(cfg *Config) (Datastore, error) {
	if cfg == nil {
		return nil, fmt.Errorf("datastore config cannot be nil")
	}
	if cfg.Backend != BackendSQLite {
		return nil, fmt.Errorf("expected SQLite datastore config")
	}
	ds, lock, err := NewOwnedDatastore(cfg)
	if err != nil {
		return nil, err
	}
	if err := lock.Close(); err != nil {
		_ = ds.Close()
		return nil, err
	}
	return ds, nil
}

func absoluteSQLitePath(path string) (string, error) {
	if err := validateSQLitePath(path); err != nil {
		return "", err
	}
	if path == "" {
		path = "/var/lib/arca-router/config.db"
	}
	return filepath.Abs(path)
}

func openOwnedSQLite(cfg Config) (Datastore, error) {
	if cfg.SQLitePath == ":memory:" {
		return openSQLite(&cfg, sqliteStable)
	}
	path, err := absoluteSQLitePath(cfg.SQLitePath)
	if err != nil {
		return nil, err
	}
	cfg.SQLitePath = path
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		if err := validateSQLiteFilePath(path + suffix); err != nil {
			return nil, err
		}
	}
	_, err = os.Lstat(path)
	if os.IsNotExist(err) {
		if err := createSQLiteFile(cfg); err != nil {
			return nil, err
		}
		return openSQLite(&cfg, sqliteReopenV3)
	}
	if err != nil {
		return nil, err
	}
	// Never use immutable=1 on a live path: committed rows (including
	// the schema row) may exist only in a crash-time WAL.
	db, err := sql.Open("sqlite3", sqliteFileURI(path)+"?mode=ro&_busy_timeout=250")
	if err != nil {
		return nil, err
	}
	version, readErr := NewSQLiteMigrationManager(db, path).GetCurrentVersion()
	if err := db.Close(); err != nil {
		return nil, err
	}
	if readErr != nil {
		return nil, fmt.Errorf("read SQLite schema: %w", readErr)
	}
	switch version {
	case 1, 2:
		result, err := rebuildLocked(context.Background(), path, nil)
		if err != nil {
			return nil, fmt.Errorf("%w (%d to 3, installed=%t backup=%q): %w",
				ErrSQLiteMigration, version, result.Installed, result.Backup, err)
		}
		slog.Info("SQLite migration complete", "from", version, "to", 3, "backup", result.Backup)
	case 3:
	default:
		if version > 3 {
			return nil, fmt.Errorf("datastore schema version %d is newer than supported version 3", version)
		}
		return nil, fmt.Errorf("unrecognized SQLite schema version %d", version)
	}
	return openSQLite(&cfg, sqliteReopenV3)
}

// A crash or ENOSPC during initial DDL must not leave an empty file at
// the configured path. Publish only a closed, synced, complete database.
func createSQLiteFile(cfg Config) error {
	path := cfg.SQLitePath
	if err := noSidecars(path); err != nil {
		return err
	}
	parent := filepath.Dir(path)
	dir, err := os.MkdirTemp(parent, ".arca-init-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	cfg.SQLitePath = filepath.Join(dir, "new.db")
	ds, err := openSQLite(&cfg, sqliteCreateV3)
	if err != nil {
		return err
	}
	if err := ds.Close(); err != nil {
		return err
	}
	if err := syncPaths(cfg.SQLitePath, dir); err != nil {
		return err
	}
	if err := noSidecars(path, cfg.SQLitePath); err != nil {
		return err
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		return fmt.Errorf("SQLite destination changed during initialization")
	}
	if err := os.Rename(cfg.SQLitePath, path); err != nil {
		return err
	}
	return syncPaths(parent, dir)
}

func checkV3Layout(ctx context.Context, tx *sql.Tx) error {
	ref, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		return err
	}
	defer func() { _ = ref.Close() }()
	ref.SetMaxOpenConns(1)
	if _, err := ref.ExecContext(ctx, schemaV3); err != nil {
		return err
	}
	var expected, actual string
	if err := ref.QueryRowContext(ctx, ddl).Scan(&expected); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, ddl).Scan(&actual); err != nil {
		return err
	}
	if actual != expected {
		return fmt.Errorf("unrecognized SQLite schema 3 layout")
	}
	return nil
}
