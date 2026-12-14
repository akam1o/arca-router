package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	// SecureBackupFileMode is used for exported configuration backups.
	SecureBackupFileMode os.FileMode = 0o600
)

// WriteConfigBackupFile writes configuration text to a new secure backup file.
func WriteConfigBackupFile(path, text string) (result error) {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("backup path must not be empty")
	}
	if ContainsRedactedSecretValue(text) {
		return fmt.Errorf("redacted configuration text cannot be restored; backup refused")
	}

	data := []byte(text)
	if len(data) == 0 || data[len(data)-1] != '\n' {
		data = append(data, '\n')
	}

	// Stage in the destination directory. Linking the completed file, unlike
	// renaming it, cannot overwrite a concurrent export or a dangling symlink.
	dir, _ := filepath.Split(path)
	if dir == "" {
		dir = "."
	}
	file, err := os.CreateTemp(dir, ".arca-backup-*.tmp")
	if err != nil {
		return fmt.Errorf("create backup file: %w", err)
	}
	defer func() {
		if err := os.Remove(file.Name()); err != nil {
			result = errors.Join(result, fmt.Errorf("remove temporary backup: %w", err))
		}
	}()

	var writeErr error
	if err := file.Chmod(SecureBackupFileMode); err != nil {
		writeErr = fmt.Errorf("restrict backup file permissions: %w", err)
	} else if _, err := file.Write(data); err != nil {
		writeErr = fmt.Errorf("write backup file: %w", err)
	} else if err := file.Sync(); err != nil {
		writeErr = fmt.Errorf("sync backup file: %w", err)
	}
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return fmt.Errorf("close backup file: %w", closeErr)
	}
	if err := os.Link(file.Name(), path); err != nil {
		return fmt.Errorf("create backup file: %w", err)
	}
	return nil
}
