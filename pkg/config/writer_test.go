package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBackupConcurrentPublish(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "before.conf")
	configs := []string{"set system host-name first", "set system host-name second"}
	results := make(chan error, len(configs))
	for _, text := range configs {
		go func() { results <- WriteConfigBackupFile(path, text) }()
	}
	success := 0
	for range configs {
		if err := <-results; err == nil {
			success++
		} else if !errors.Is(err, os.ErrExist) {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil || success != 1 || (string(data) != configs[0]+"\n" && string(data) != configs[1]+"\n") {
		t.Fatalf("successful writers = %d, data = %q, err = %v", success, data, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatalf("unexpected staging files: %v, err = %v", entries, err)
	}
}

func TestBackupRejectsRedactedSecretsOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "before.conf")
	if err := WriteConfigBackupFile(path, `set system services snmp community "<redacted>"`); err == nil {
		t.Fatal("accepted an unrestorable secret")
	}
	if err := WriteConfigBackupFile(path, `set interfaces ge-0/0/0 description "<redacted>"`); err != nil {
		t.Fatal(err)
	}
}

func TestWriteConfigBackupFileCreatesSecureFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "backup.conf")

	if err := WriteConfigBackupFile(path, "set system host-name router"); err != nil {
		t.Fatalf("WriteConfigBackupFile() error = %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if string(data) != "set system host-name router\n" {
		t.Fatalf("backup content = %q, want trailing newline", string(data))
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat() error = %v", err)
	}
	if got := info.Mode().Perm(); got != SecureBackupFileMode {
		t.Fatalf("backup mode = %04o, want %04o", got, SecureBackupFileMode)
	}
}

func TestWriteConfigBackupFileRefusesOverwrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "backup.conf")
	if err := os.WriteFile(path, []byte("existing\n"), SecureBackupFileMode); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	err := WriteConfigBackupFile(path, "set system host-name router")
	if err == nil || !strings.Contains(err.Error(), "create backup file") {
		t.Fatalf("WriteConfigBackupFile() error = %v, want create failure", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if string(data) != "existing\n" {
		t.Fatalf("backup content = %q, want existing content preserved", string(data))
	}
}

func TestWriteConfigBackupFileRejectsEmptyPath(t *testing.T) {
	err := WriteConfigBackupFile(" \t", "set system host-name router")
	if err == nil || !strings.Contains(err.Error(), "backup path must not be empty") {
		t.Fatalf("WriteConfigBackupFile() error = %v, want empty path error", err)
	}
}
