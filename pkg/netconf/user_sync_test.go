package netconf

import (
	"crypto/ed25519"
	"crypto/rand"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/akam1o/arca-router/pkg/auth"
)

func testAuthorizedKey(t *testing.T) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey() error = %v", err)
	}
	key, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatalf("NewPublicKey() error = %v", err)
	}
	return string(ssh.MarshalAuthorizedKey(key))
}

func TestKeyOnlySyncPreservesPlaceholderAndRepairsDrift(t *testing.T) {
	db := newTestUserDatabase(t)
	users := map[string]ConfigUser{"robot": {Role: RoleReadOnly, SSHKey: testAuthorizedKey(t)}}
	syncUser := func() *User {
		t.Helper()
		if err := db.SyncConfigUsers(users); err != nil {
			t.Fatal(err)
		}
		user, err := db.GetUser("robot")
		if err != nil {
			t.Fatal(err)
		}
		return user
	}
	first := syncUser()
	if syncUser().PasswordHash != first.PasswordHash {
		t.Fatal("unchanged key-only account was rehashed")
	}
	hash, err := auth.HashPassword("TemporaryPass123")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateUser("robot", hash, RoleAdmin, true); err != nil {
		t.Fatal(err)
	}
	if user := syncUser(); user.PasswordHash != first.PasswordHash || user.Role != RoleReadOnly {
		t.Fatal("drifted user was not reconciled")
	}
	if err := db.SyncConfigUsers(nil); err != nil {
		t.Fatal(err)
	}
	if syncUser().PasswordHash == first.PasswordHash {
		t.Fatal("removed user's placeholder was retained")
	}
}

func TestSyncConfigUsersCreatesUpdatesAndRemovesConfigUsers(t *testing.T) {
	userDB := newTestUserDatabase(t)
	hash, err := auth.HashPassword("ConfigPass123")
	if err != nil {
		t.Fatalf("HashPassword() error = %v", err)
	}
	toolHash, err := auth.HashPassword("ToolPass123")
	if err != nil {
		t.Fatalf("HashPassword() error = %v", err)
	}
	if err := userDB.CreateUser("tooluser", toolHash, RoleAdmin); err != nil {
		t.Fatalf("CreateUser() error = %v", err)
	}
	key := testAuthorizedKey(t)

	if err := userDB.SyncConfigUsers(map[string]ConfigUser{
		"alice": {PasswordHash: hash, Role: RoleAdmin},
		"robot": {Role: RoleOperator, SSHKey: key},
	}); err != nil {
		t.Fatalf("SyncConfigUsers() error = %v", err)
	}
	if user, err := userDB.VerifyPassword("alice", "ConfigPass123"); err != nil || user.Role != RoleAdmin {
		t.Fatalf("VerifyPassword(alice) = %#v, %v; want admin", user, err)
	}
	if _, err := userDB.VerifyPassword("robot", ""); err == nil {
		t.Fatal("VerifyPassword(robot) succeeded for a key-only user")
	}
	keys, err := userDB.ListPublicKeys("robot")
	if err != nil || len(keys) != 1 {
		t.Fatalf("ListPublicKeys(robot) = %#v, %v; want one key", keys, err)
	}

	// Change alice's role, drop robot, and leave the tool-created user alone.
	if err := userDB.SyncConfigUsers(map[string]ConfigUser{
		"alice": {PasswordHash: hash, Role: RoleReadOnly},
	}); err != nil {
		t.Fatalf("SyncConfigUsers() second error = %v", err)
	}
	if user, err := userDB.GetUser("alice"); err != nil || user.Role != RoleReadOnly {
		t.Fatalf("GetUser(alice) = %#v, %v; want read-only", user, err)
	}
	if _, err := userDB.GetUser("robot"); err == nil {
		t.Fatal("GetUser(robot) found a user removed from the configuration")
	}
	if keys, _ := userDB.ListPublicKeys("robot"); len(keys) != 0 {
		t.Fatalf("ListPublicKeys(robot) = %#v, want none", keys)
	}
	if _, err := userDB.VerifyPassword("tooluser", "ToolPass123"); err != nil {
		t.Fatalf("VerifyPassword(tooluser) error = %v, want tool-created user kept", err)
	}
}
