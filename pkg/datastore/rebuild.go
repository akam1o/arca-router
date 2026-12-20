package datastore

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
)

// The rebuild replaces the database file and cannot run as an in-place
// SQL migration on an open connection pool.
type rebuildResult struct {
	Backup string
	// Installed remains true even if directory sync or post-install checks fail.
	Installed bool
}

// All SQLite users (including external tools) must stay stopped until return.
// The process lock spans the close/rename gap that SQLite locks cannot cover.
func rebuildSQLiteV3(ctx context.Context, path string, hook func(string) error) (result rebuildResult, err error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return result, fmt.Errorf("offline rebuild requires an absolute database path")
	}
	lock, err := AcquireSQLiteProcessLock(path)
	if err != nil {
		return result, err
	}
	defer func() {
		if closeErr := lock.Close(); err == nil {
			err = closeErr
		}
	}()
	return rebuildLocked(ctx, path, hook)
}

// The caller owns the process lock through verification and reopen.
func rebuildLocked(ctx context.Context, path string, hook func(string) error) (result rebuildResult, err error) {
	step := func(stage string) error {
		if hook != nil {
			if err := hook(stage); err != nil {
				return fmt.Errorf("%s: %w", stage, err)
			}
		}
		return ctx.Err()
	}
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		if err := validateSQLiteFilePath(path + suffix); err != nil {
			return result, err
		}
	}
	// Keep this descriptor open until SQLite closes: closing another fd on
	// the same inode can drop the process's POSIX record locks.
	src, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return result, err
	}
	defer func() { _ = src.Close() }()
	info, err := src.Stat()
	if err != nil {
		return result, err
	}
	if err := validateSQLiteFileInfo(path, info); err != nil {
		return result, err
	}
	owner := info.Sys().(*syscall.Stat_t)
	if int(owner.Uid) != os.Geteuid() {
		return result, fmt.Errorf("run offline rebuild as the database owner")
	}
	db, err := sql.Open("sqlite3", sqliteFileURI(path)+"?mode=rw&_busy_timeout=250&_synchronous=FULL")
	if err != nil {
		return result, err
	}
	defer func() { _ = db.Close() }()
	conn, err := db.Conn(ctx)
	if err != nil {
		return result, err
	}
	defer func() { _ = conn.Close() }()
	// Enter WAL through the normal shared-memory protocol first. Opening in
	// exclusive mode from the outset bypasses an existing crash-time SHM.
	var schemaCookie int
	if err := conn.QueryRowContext(ctx, "PRAGMA schema_version").Scan(&schemaCookie); err != nil {
		return result, err
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA locking_mode=EXCLUSIVE; BEGIN EXCLUSIVE; COMMIT"); err != nil {
		return result, fmt.Errorf("exclusive SQLite access required: %w", err)
	}
	if err := truncateWAL(ctx, conn); err != nil {
		return result, err
	}
	version, err := validateLegacy(ctx, conn)
	if err != nil {
		return result, err
	}
	parent := filepath.Dir(path)
	info, err = src.Stat()
	if err != nil {
		return result, err
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(parent, &fs); err != nil {
		return result, err
	}
	// Allow for the original snapshot, destination and its WAL, plus a
	// private v1 conversion copy. ENOSPC can still occur during any write.
	copies := uint64(3)
	if version == 1 {
		copies++
	}
	if uint64(fs.Bavail)*uint64(fs.Bsize)/copies < uint64(info.Size()) {
		return result, fmt.Errorf("insufficient free space for offline SQLite rebuild")
	}
	dir, err := os.MkdirTemp(parent, ".arca-rebuild-")
	if err != nil {
		return result, err
	}
	// Never reuse a previous attempt's backup or work files. Only a fully
	// synced and validated snapshot gets the final backup name.
	partial := filepath.Join(dir, "backup.partial")
	defer func() {
		// Only disposable files in this attempt's private directory. Never
		// unlink the source's SQLite sidecars or any published snapshot.
		for _, name := range []string{"backup.partial", "upgrade.db", "new.db"} {
			for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
				_ = os.Remove(filepath.Join(dir, name+suffix))
			}
		}
		_ = os.Remove(dir) // succeeds only before backup publication
	}()
	if err := copySnapshot(src, partial, info); err != nil {
		return result, err
	}
	if err := verifySnapshot(ctx, partial, version); err != nil {
		return result, err
	}
	backup := filepath.Join(dir, "backup.db")
	if err := os.Rename(partial, backup); err != nil {
		return result, err
	}
	result.Backup = backup
	if err := syncPaths(dir, parent); err != nil {
		return result, err
	}
	if err := step("backup"); err != nil {
		return result, err
	}
	input := backup
	if version == 1 {
		input = filepath.Join(dir, "upgrade.db")
		if err := copySnapshot(src, input, info); err != nil {
			return result, err
		}
		if err := upgradePrivateCopy(ctx, input); err != nil {
			return result, err
		}
		if err := step("upgrade"); err != nil {
			return result, err
		}
	}
	target := filepath.Join(dir, "new.db")
	if err := buildV3(ctx, input, target, step); err != nil {
		return result, err
	}
	if err := verifyV3(ctx, target); err != nil {
		return result, err
	}
	if err := os.Chown(target, -1, int(owner.Gid)); err != nil {
		return result, err
	}
	if err := syncPaths(target, dir); err != nil {
		return result, err
	}
	staged, err := os.Lstat(target)
	if err != nil {
		return result, err
	}
	if err := step("verified"); err != nil {
		return result, err
	}
	if err := conn.Close(); err != nil {
		return result, err
	}
	if err := db.Close(); err != nil {
		return result, err
	}
	if err := step("before-rename"); err != nil {
		return result, err
	}
	for file, before := range map[string]os.FileInfo{path: info, target: staged} {
		current, err := os.Lstat(file)
		if err != nil || !os.SameFile(before, current) || current.Size() != before.Size() ||
			!current.ModTime().Equal(before.ModTime()) || validateSQLiteFileInfo(file, current) != nil {
			return result, fmt.Errorf("database changed during rebuild: %s", filepath.Base(file))
		}
	}
	if err := noSidecars(path, target, backup); err != nil {
		return result, err
	}
	if err := syncPaths(path, parent); err != nil {
		return result, err
	}
	if err := os.Rename(target, path); err != nil {
		return result, err
	}
	result.Installed = true
	if err := step("renamed"); err != nil {
		return result, err
	}
	if err := syncPaths(parent, dir); err != nil {
		return result, err
	}
	return result, verifyV3(ctx, path)
}

func sqliteFileURI(path string) string {
	u := url.URL{Scheme: "file", Path: path}
	return u.String()
}

func truncateWAL(ctx context.Context, q sqliteRowQuery) error {
	var busy, pages, done int
	if err := q.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &pages, &done); err != nil {
		return err
	}
	if busy != 0 || pages != done || pages > 0 {
		return fmt.Errorf("incomplete SQLite WAL checkpoint")
	}
	return nil
}

func noSidecars(paths ...string) error {
	for _, path := range paths {
		for _, suffix := range []string{"-wal", "-shm", "-journal"} {
			if _, err := os.Lstat(path + suffix); !os.IsNotExist(err) {
				return fmt.Errorf("cannot rule out SQLite sidecar %s for %s", suffix, filepath.Base(path))
			}
		}
	}
	return nil
}

func syncPaths(paths ...string) error {
	for _, path := range paths {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		err = f.Sync()
		closeErr := f.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

func copySnapshot(src *os.File, dest string, info os.FileInfo) error {
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, secureSQLiteFilePerms)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if err := f.Chown(-1, int(info.Sys().(*syscall.Stat_t).Gid)); err != nil {
		return err
	}
	if _, err := io.CopyN(f, io.NewSectionReader(src, 0, info.Size()), info.Size()); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	return f.Close()
}
