package datastore

import (
	"os"
	"syscall"
	"testing"
)

// Debian 13 login sessions default to umask 0002, which makes t.TempDir()
// group-writable and trips the datastore directory permission check.
func TestMain(m *testing.M) {
	syscall.Umask(0o022)
	os.Exit(m.Run())
}
