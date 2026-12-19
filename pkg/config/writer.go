package config

import (
	"fmt"
	"os"
	"strings"

	"github.com/akam1o/arca-router/internal/privatefile"
)

const (
	// SecureBackupFileMode is used for exported configuration backups.
	SecureBackupFileMode os.FileMode = 0o600
)

// WriteConfigBackupFile writes configuration text to a new secure backup file.
func WriteConfigBackupFile(path, text string) error {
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

	return privatefile.WriteNew(path, "backup", data)
}
