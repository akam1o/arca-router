package frr

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	// DefaultConfigPath is the default FRR configuration file path
	DefaultConfigPath = "/etc/frr/frr.conf"

	// DefaultConfigMode is the default file mode for FRR config
	DefaultConfigMode = 0640 // root:frr read/write

	// BackupExtension is the extension for backup files
	BackupExtension = ".bak"

	maxFRRBackupPathAttempts = 100
)

// frrReloadScriptPaths lists where distributions install frr-reload.py:
// Debian's frr-pythontools uses /usr/lib/frr, RHEL's frr uses /usr/libexec/frr.
var frrReloadScriptPaths = []string{
	"/usr/lib/frr/frr-reload.py",
	"/usr/libexec/frr/frr-reload.py",
}

// findFRRReloadScript returns the first installed frr-reload.py. When none is
// installed it returns the stat error of the first candidate.
func findFRRReloadScript() (string, error) {
	var firstErr error
	for _, path := range frrReloadScriptPaths {
		_, err := os.Stat(path)
		if err == nil {
			return path, nil
		}
		if firstErr == nil || (os.IsNotExist(firstErr) && !os.IsNotExist(err)) {
			firstErr = err
		}
	}
	return "", firstErr
}

// ApplyMode defines how to apply FRR configuration
type ApplyMode string

const (
	// ApplyModeAuto automatically selects the best available method
	ApplyModeAuto ApplyMode = "auto"

	// ApplyModeFRRReload uses frr-reload.py script
	ApplyModeFRRReload ApplyMode = "frr-reload"

	// ApplyModeVtysh uses vtysh -f command
	ApplyModeVtysh ApplyMode = "vtysh"
)

// Reloader manages FRR configuration application.
type Reloader struct {
	// ConfigPath is the FRR configuration file path
	ConfigPath string

	// ApplyMode determines how to apply configuration
	ApplyMode ApplyMode

	// BackupEnabled enables automatic backup before applying
	BackupEnabled bool

	// AutoRollback enables automatic rollback on apply failure
	AutoRollback bool
}

// NewReloader creates a new FRR configuration reloader.
func NewReloader() *Reloader {
	return &Reloader{
		ConfigPath:    DefaultConfigPath,
		ApplyMode:     ApplyModeAuto,
		BackupEnabled: true,
		AutoRollback:  true,
	}
}

// ValidateConfig validates FRR configuration file using vtysh --dryrun.
func (r *Reloader) ValidateConfig(ctx context.Context, configPath string) error {
	// Check if vtysh exists in a trusted system path and get its path.
	vtyshPath, err := lookupVtyshPath()
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return NewPermissionDeniedError("find vtysh", err)
		}
		return NewToolNotFoundError("vtysh")
	}

	// vtysh has no --check option; -C/--dryrun with -f/--inputfile parses the file without applying it.
	cmd := exec.CommandContext(ctx, vtyshPath, "--dryrun", "--inputfile", configPath)
	output, err := cmd.CombinedOutput()
	if err != nil {
		commandErr := commandFailureError(output, err)
		if commandFailureLooksPermissionDenied(output, err) {
			return NewPermissionDeniedError("validate FRR config with vtysh", commandErr)
		}
		return NewValidateError(
			fmt.Sprintf("FRR configuration validation failed: %s", string(output)),
			commandErr,
		)
	}

	return nil
}

// BackupConfig creates a backup of the current FRR configuration.
func (r *Reloader) BackupConfig() (string, error) {
	return r.backupConfig(time.Now())
}

func (r *Reloader) backupConfig(now time.Time) (string, error) {
	// Check if config file exists
	if _, err := os.Stat(r.ConfigPath); os.IsNotExist(err) {
		// No config to backup (first time setup)
		return "", nil
	} else if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return "", NewPermissionDeniedError("stat FRR config for backup", err)
		}
		return "", NewBackupError("failed to stat current config", err)
	}

	if err := r.checkConfigDirectoryWriteAccess("write FRR config backup"); err != nil {
		return "", err
	}

	// Create backup path with timestamp
	timestamp := now.Format("20060102-150405")

	// Read current config
	data, err := os.ReadFile(r.ConfigPath)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return "", NewPermissionDeniedError("read FRR config for backup", err)
		}
		return "", NewBackupError("failed to read current config", err)
	}

	return r.writeUniqueBackupFile(data, timestamp)
}

func (r *Reloader) writeUniqueBackupFile(data []byte, timestamp string) (string, error) {
	for attempt := 0; attempt < maxFRRBackupPathAttempts; attempt++ {
		backupPath := frrBackupPath(r.ConfigPath, timestamp, attempt)
		if err := writeBackupFileExclusive(backupPath, data); err != nil {
			if errors.Is(err, os.ErrExist) {
				continue
			}
			if errors.Is(err, os.ErrPermission) {
				return "", NewPermissionDeniedError("write FRR config backup", err)
			}
			return "", NewBackupError("failed to write backup file", err)
		}
		return backupPath, nil
	}

	return "", NewBackupError(
		fmt.Sprintf("failed to choose unique FRR config backup path after %d attempts", maxFRRBackupPathAttempts),
		nil,
	)
}

func frrBackupPath(configPath, timestamp string, attempt int) string {
	backupPath := fmt.Sprintf("%s%s.%s", configPath, BackupExtension, timestamp)
	if attempt == 0 {
		return backupPath
	}
	return fmt.Sprintf("%s.%d", backupPath, attempt)
}

func writeBackupFileExclusive(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, DefaultConfigMode)
	if err != nil {
		return err
	}
	cleanup := true
	closed := false
	defer func() {
		if !closed {
			_ = file.Close()
		}
		if cleanup {
			_ = os.Remove(path)
		}
	}()

	if _, err := file.Write(data); err != nil {
		return err
	}
	if err := file.Chmod(DefaultConfigMode); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		closed = true
		return err
	}
	closed = true
	cleanup = false
	return nil
}

// RestoreBackup restores FRR configuration from backup.
func (r *Reloader) RestoreBackup(ctx context.Context, backupPath string) error {
	if backupPath == "" {
		return NewRollbackError("no backup to restore", nil)
	}

	// Check if backup exists
	if _, err := os.Stat(backupPath); os.IsNotExist(err) {
		return NewRollbackError(fmt.Sprintf("backup file not found: %s", backupPath), err)
	}

	// Read backup
	data, err := os.ReadFile(backupPath)
	if err != nil {
		return NewRollbackError("failed to read backup file", err)
	}

	// Write config atomically
	if err := r.writeConfigAtomic(data); err != nil {
		return NewRollbackError("failed to restore backup", err)
	}

	// Apply restored config
	if err := r.applyConfigInternal(ctx); err != nil {
		return NewRollbackError("failed to apply restored config", err)
	}

	return nil
}

// WriteConfig writes FRR configuration to file atomically.
func (r *Reloader) WriteConfig(configContent string) error {
	return r.writeConfigAtomic([]byte(configContent))
}

// writeConfigAtomic writes config file atomically using temp file + rename.
// Preserves existing file ownership, group, and permissions if the file exists.
func (r *Reloader) writeConfigAtomic(data []byte) error {
	if err := r.checkConfigWriteAccess(); err != nil {
		return err
	}

	// Get existing file info to preserve ownership and permissions
	var existingStat *os.FileInfo
	if stat, err := os.Stat(r.ConfigPath); err == nil {
		existingStat = &stat
	}

	// Create temp file in same directory as target config
	dir := filepath.Dir(r.ConfigPath)
	tmpFile, err := os.CreateTemp(dir, "frr.conf.tmp.*")
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return NewPermissionDeniedError("create temporary FRR config", err)
		}
		return NewApplyError("failed to create temp file", err)
	}
	tmpPath := tmpFile.Name()

	// Clean up temp file on error
	defer func() {
		if tmpFile != nil {
			if err := tmpFile.Close(); err != nil {
				_ = err
			}
			if err := os.Remove(tmpPath); err != nil {
				_ = err
			}
		}
	}()

	// Write data to temp file
	if _, err := tmpFile.Write(data); err != nil {
		if errors.Is(err, os.ErrPermission) {
			return NewPermissionDeniedError("write temporary FRR config", err)
		}
		return NewApplyError("failed to write temp file", err)
	}

	// Fsync to ensure data is written to disk
	if err := tmpFile.Sync(); err != nil {
		return NewApplyError("failed to sync temp file", err)
	}

	// Close temp file
	if err := tmpFile.Close(); err != nil {
		return NewApplyError("failed to close temp file", err)
	}
	tmpFile = nil // Mark as closed

	// Set permissions
	mode := os.FileMode(DefaultConfigMode)
	if existingStat != nil {
		mode = (*existingStat).Mode().Perm()
	}
	if err := os.Chmod(tmpPath, mode); err != nil {
		return NewPermissionDeniedError("chmod config file", err)
	}

	// Preserve ownership if we have existing file stats
	// Note: Chown requires root/CAP_CHOWN, so this may fail in some environments
	if existingStat != nil {
		if err := preserveOwnership(tmpPath, *existingStat); err != nil {
			// Ownership preservation is best-effort - continue on failure
			// This is acceptable because arca-routerd runs as root in production
			// where chown will succeed
			_ = err
		}
	}

	// Atomic rename
	if err := os.Rename(tmpPath, r.ConfigPath); err != nil {
		if errors.Is(err, os.ErrPermission) {
			return NewPermissionDeniedError("replace FRR config file", err)
		}
		return NewApplyError("failed to rename config file", err)
	}

	// Fsync parent directory to ensure rename is durable
	if err := syncDir(dir); err != nil {
		// Directory fsync is best-effort - continue on failure
		// The rename already succeeded; this is an optimization for crash consistency
		_ = err
	}

	return nil
}

func (r *Reloader) checkConfigWriteAccess() error {
	if err := r.checkConfigDirectoryWriteAccess("write FRR config directory"); err != nil {
		return err
	}

	info, err := os.Stat(r.ConfigPath)
	if err == nil {
		if info.IsDir() {
			return NewApplyError(fmt.Sprintf("FRR config path is a directory: %s", r.ConfigPath), nil)
		}
		return nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if errors.Is(err, os.ErrPermission) {
		return NewPermissionDeniedError("stat FRR config file", err)
	}
	return NewApplyError("stat FRR config file", err)
}

func (r *Reloader) checkConfigDirectoryWriteAccess(operation string) error {
	dir := filepath.Dir(r.ConfigPath)
	if err := checkPathAccess(dir, processAccessWrite|processAccessExecute); err != nil {
		if IsPermissionDenied(err) {
			return NewPermissionDeniedError(operation, err)
		}
		return NewApplyError("check FRR config directory", err)
	}
	return nil
}

// preserveOwnership preserves the ownership (uid/gid) of the original file.
// This requires appropriate privileges (root or CAP_CHOWN).
func preserveOwnership(path string, origStat os.FileInfo) error {
	// Get original file's uid/gid using syscall
	if sysStat, ok := origStat.Sys().(*syscall.Stat_t); ok {
		if err := os.Chown(path, int(sysStat.Uid), int(sysStat.Gid)); err != nil {
			// Without CAP_CHOWN the service user can still keep the original
			// group (e.g. frr) when it is a member of that group.
			return os.Chown(path, -1, int(sysStat.Gid))
		}
	}
	return nil // Best effort - if we can't get sys info, skip
}

// syncDir fsyncs a directory to ensure metadata changes are durable.
func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() {
		if err := dir.Close(); err != nil {
			_ = err
		}
	}()
	return dir.Sync()
}

// ApplyConfig applies FRR configuration with validation and optional rollback.
func (r *Reloader) ApplyConfig(ctx context.Context, configContent string) error {
	var backupPath string
	var err error

	// Step 1: Create backup if enabled
	if r.BackupEnabled {
		backupPath, err = r.BackupConfig()
		if err != nil {
			return err
		}
	}

	// Step 2: Write new config atomically
	if err := r.WriteConfig(configContent); err != nil {
		return err
	}

	// Step 3: Validate new config
	if err := r.ValidateConfig(ctx, r.ConfigPath); err != nil {
		// Validation failed - rollback if enabled
		if r.AutoRollback && backupPath != "" {
			if rollbackErr := r.RestoreBackup(ctx, backupPath); rollbackErr != nil {
				// Rollback also failed - return both errors
				return NewApplyError(
					fmt.Sprintf("validation failed and rollback failed: validation=%v, rollback=%v", err, rollbackErr),
					err,
				)
			}
			return NewApplyError("validation failed, rolled back to previous config", err)
		}
		return err
	}

	// Step 4: Apply config to FRR
	if err := r.applyConfigInternal(ctx); err != nil {
		// Apply failed - rollback if enabled
		if r.AutoRollback && backupPath != "" {
			if rollbackErr := r.RestoreBackup(ctx, backupPath); rollbackErr != nil {
				return NewApplyError(
					fmt.Sprintf("apply failed and rollback failed: apply=%v, rollback=%v", err, rollbackErr),
					err,
				)
			}
			return NewApplyError("apply failed, rolled back to previous config", err)
		}
		return err
	}

	return nil
}

// applyConfigInternal applies FRR configuration using the selected mode.
func (r *Reloader) applyConfigInternal(ctx context.Context) error {
	mode := r.ApplyMode

	// Auto mode: use frr-reload.py, and fall back to vtysh -f only when the
	// script is not installed. vtysh -f merges into the running config and
	// cannot remove anything, so a failed reload must not be retried with it.
	if mode == ApplyModeAuto {
		err := r.applyWithFRRReload(ctx)
		if err == nil || !HasErrorCode(err, ErrCodeToolNotFound) {
			return err
		}
		mode = ApplyModeVtysh
	}

	switch mode {
	case ApplyModeFRRReload:
		return r.applyWithFRRReload(ctx)
	case ApplyModeVtysh:
		return r.applyWithVtysh(ctx)
	default:
		return NewApplyError(fmt.Sprintf("unsupported apply mode: %s", mode), nil)
	}
}

// applyWithFRRReload applies config using frr-reload.py script.
func (r *Reloader) applyWithFRRReload(ctx context.Context) error {
	script, err := findFRRReloadScript()
	if err != nil {
		if os.IsNotExist(err) {
			return NewToolNotFoundError("frr-reload.py")
		}
		if errors.Is(err, os.ErrPermission) {
			return NewPermissionDeniedError("stat frr-reload.py", err)
		}
		return NewApplyError("stat frr-reload.py", err)
	}

	// Run frr-reload.py --reload <config>. By default it logs to
	// /var/log/frr/frr-reload.log and writes its temp file under /var/run/frr,
	// neither of which the hardened arca-routerd service can write.
	cmd := exec.CommandContext(ctx, script, frrReloadArgs(r.ConfigPath, frrReloadSupportsLogfile(script))...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		commandErr := commandFailureError(output, err)
		if commandFailureLooksPermissionDenied(output, err) {
			return NewPermissionDeniedError("run frr-reload.py", commandErr)
		}
		return NewApplyError(
			fmt.Sprintf("frr-reload.py failed: %s", string(output)),
			commandErr,
		)
	}

	return nil
}

func frrReloadArgs(configPath string, logfile bool) []string {
	args := []string{"--stdout", "--rundir", os.TempDir()}
	if logfile {
		// FRR 10.6+ opens the reload log even with --stdout.
		args = append(args, "--logfile", filepath.Join(os.TempDir(), "frr-reload.log"))
	}
	return append(args, "--reload", configPath)
}

// frrReloadSupportsLogfile reports whether frr-reload.py accepts --logfile,
// which FRR 10.6 added; older versions reject unknown options.
func frrReloadSupportsLogfile(script string) bool {
	content, err := os.ReadFile(script)
	return err == nil && bytes.Contains(content, []byte(`"--logfile"`))
}

// applyWithVtysh applies config using vtysh -f command.
func (r *Reloader) applyWithVtysh(ctx context.Context) error {
	// Check if vtysh exists in a trusted system path and get its path.
	vtyshPath, err := lookupVtyshPath()
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return NewPermissionDeniedError("find vtysh", err)
		}
		return NewToolNotFoundError("vtysh")
	}

	// Step 1: Apply config with vtysh -f
	cmd := exec.CommandContext(ctx, vtyshPath, "-f", r.ConfigPath)
	output, err := cmd.CombinedOutput()
	if err != nil {
		commandErr := commandFailureError(output, err)
		if commandFailureLooksPermissionDenied(output, err) {
			return NewPermissionDeniedError("apply FRR config with vtysh", commandErr)
		}
		return NewApplyError(
			fmt.Sprintf("vtysh -f failed: %s", string(output)),
			commandErr,
		)
	}

	// Step 2: Save config with vtysh -c 'write memory'
	cmd = exec.CommandContext(ctx, vtyshPath, "-c", "write memory")
	output, err = cmd.CombinedOutput()
	if err != nil {
		commandErr := commandFailureError(output, err)
		if commandFailureLooksPermissionDenied(output, err) {
			return NewPermissionDeniedError("persist FRR config with vtysh", commandErr)
		}
		return NewApplyError(
			fmt.Sprintf("vtysh -c 'write memory' failed: %s", string(output)),
			commandErr,
		)
	}

	return nil
}

// GetApplyMethodInfo returns information about available apply methods.
func GetApplyMethodInfo() map[ApplyMode]bool {
	return map[ApplyMode]bool{
		ApplyModeFRRReload: isFRRReloadAvailable(),
		ApplyModeVtysh:     isVtyshAvailable(),
	}
}

// isFRRReloadAvailable checks if frr-reload.py is available.
func isFRRReloadAvailable() bool {
	_, err := findFRRReloadScript()
	return err == nil
}

// isVtyshAvailable checks if vtysh is available.
func isVtyshAvailable() bool {
	_, err := lookupVtyshPath()
	return err == nil
}

// CleanupOldBackups removes old backup files, keeping only the most recent N backups.
func (r *Reloader) CleanupOldBackups(keepCount int) error {
	if keepCount < 0 {
		return fmt.Errorf("backup keep count must not be negative: %d", keepCount)
	}

	// Find all backup files
	pattern := fmt.Sprintf("%s%s.*", r.ConfigPath, BackupExtension)
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return fmt.Errorf("failed to find backup files: %w", err)
	}

	// Sort by modification time (newest first)
	type fileInfo struct {
		path    string
		modTime time.Time
	}
	var files []fileInfo
	for _, match := range matches {
		info, err := os.Stat(match)
		if err != nil {
			continue
		}
		files = append(files, fileInfo{path: match, modTime: info.ModTime()})
	}

	// Sort by modification time descending
	for i := 0; i < len(files)-1; i++ {
		for j := i + 1; j < len(files); j++ {
			if files[i].modTime.Before(files[j].modTime) {
				files[i], files[j] = files[j], files[i]
			}
		}
	}

	// Remove old backups
	for i := keepCount; i < len(files); i++ {
		if err := os.Remove(files[i].path); err != nil {
			return fmt.Errorf("failed to remove old backup %s: %w", files[i].path, err)
		}
	}

	return nil
}

// ShowRunningConfig retrieves the current running configuration from FRR.
func ShowRunningConfig(ctx context.Context) (string, error) {
	// Check if vtysh exists in a trusted system path and get its path.
	vtyshPath, err := lookupVtyshPath()
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return "", NewPermissionDeniedError("find vtysh", err)
		}
		return "", NewToolNotFoundError("vtysh")
	}

	// Run vtysh -c 'show running-config'
	output, diagnostics, err := runVtysh(ctx, vtyshPath, "-c", "show running-config")
	if err != nil {
		return "", NewApplyError(
			fmt.Sprintf("vtysh -c 'show running-config' failed: %s", string(diagnostics)),
			err,
		)
	}

	return strings.TrimSpace(string(output)), nil
}
