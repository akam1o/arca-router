package netconf

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/akam1o/arca-router/pkg/auth"
)

// ConfigUser is a NETCONF user defined by `security users` in the router
// configuration. PasswordHash is the stored argon2id hash; it is empty for
// users that authenticate with SSHKey only.
type ConfigUser struct {
	PasswordHash string
	Role         string
	SSHKey       string
}

const configManagedUsersSchema = `CREATE TABLE IF NOT EXISTS config_managed_users (
	username TEXT PRIMARY KEY
)`

// SyncConfigUsers makes the users defined in the router configuration the
// NETCONF users they describe. Users created earlier by the configuration and
// since removed from it are deleted; users created by other means (for example
// the netconf-userdb tool) are left alone unless the configuration defines a
// user with the same name, which then takes the user over.
func (udb *UserDatabase) SyncConfigUsers(users map[string]ConfigUser) error {
	db, err := udb.database()
	if err != nil {
		return err
	}
	udb.syncMu.Lock()
	defer udb.syncMu.Unlock()
	if _, err := db.Exec(configManagedUsersSchema); err != nil {
		return fmt.Errorf("create config-managed users table: %w", err)
	}

	managed := make(map[string]bool)
	rows, err := db.Query("SELECT username FROM config_managed_users")
	if err != nil {
		return fmt.Errorf("list config-managed users: %w", err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			_ = rows.Close()
			return fmt.Errorf("list config-managed users: %w", err)
		}
		managed[name] = true
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("list config-managed users: %w", err)
	}

	var syncErrs []string
	// Retain only placeholders generated here for current key-only users.
	// Never trust an existing database hash as proof of disabled passwords.
	next := make(map[string]string)
	for name, user := range users {
		if user.PasswordHash == "" {
			user.PasswordHash = udb.keyOnlyHashes[name]
			if user.PasswordHash == "" {
				hash, err := unusablePasswordHash()
				if err != nil {
					syncErrs = append(syncErrs, fmt.Sprintf("%s: %v", name, err))
					continue
				}
				user.PasswordHash = hash
			}
			next[name] = user.PasswordHash
		}
		if err := udb.syncConfigUser(name, user); err != nil {
			syncErrs = append(syncErrs, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		if _, err := db.Exec("INSERT OR IGNORE INTO config_managed_users (username) VALUES (?)", name); err != nil {
			syncErrs = append(syncErrs, fmt.Sprintf("%s: mark config-managed: %v", name, err))
		}
	}
	udb.keyOnlyHashes = next
	for name := range managed {
		if _, ok := users[name]; ok {
			continue
		}
		if err := udb.removeUserAndKeys(name); err != nil {
			syncErrs = append(syncErrs, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		if _, err := db.Exec("DELETE FROM config_managed_users WHERE username = ?", name); err != nil {
			syncErrs = append(syncErrs, fmt.Sprintf("%s: unmark config-managed: %v", name, err))
		}
	}
	if len(syncErrs) > 0 {
		return fmt.Errorf("sync NETCONF users from configuration: %s", strings.Join(syncErrs, "; "))
	}
	return nil
}

func (udb *UserDatabase) syncConfigUser(name string, user ConfigUser) error {
	role := strings.TrimSpace(user.Role)
	if role == "" {
		role = RoleReadOnly
	}
	current, getErr := udb.GetUser(name)
	if getErr != nil {
		if err := udb.CreateUser(name, user.PasswordHash, role); err != nil {
			return err
		}
	} else if current.PasswordHash != user.PasswordHash || current.Role != role || !current.Enabled {
		if err := udb.UpdateUser(name, user.PasswordHash, role, true); err != nil {
			return err
		}
	}
	return udb.syncConfigUserKey(name, user.SSHKey)
}

// syncConfigUserKey makes the configured key the only public key of a
// configuration-managed user.
func (udb *UserDatabase) syncConfigUserKey(name, authorizedKey string) error {
	wantFingerprint := ""
	var key ssh.PublicKey
	var comment string
	if strings.TrimSpace(authorizedKey) != "" {
		parsed, parsedComment, _, _, err := ssh.ParseAuthorizedKey([]byte(authorizedKey))
		if err != nil {
			return fmt.Errorf("parse ssh-key: %w", err)
		}
		key, comment = parsed, parsedComment
		wantFingerprint = ssh.FingerprintSHA256(key)
	}
	existing, err := udb.ListPublicKeys(name)
	if err != nil {
		return err
	}
	have := false
	for _, record := range existing {
		if record.Fingerprint == wantFingerprint {
			have = true
			continue
		}
		if err := udb.RemovePublicKey(record.Fingerprint); err != nil {
			return err
		}
	}
	if key == nil || have {
		return nil
	}
	keyData := base64.StdEncoding.EncodeToString(key.Marshal())
	return udb.AddPublicKey(name, key.Type(), keyData, wantFingerprint, comment)
}

func (udb *UserDatabase) removeUserAndKeys(name string) error {
	keys, err := udb.ListPublicKeys(name)
	if err != nil {
		return err
	}
	for _, record := range keys {
		if err := udb.RemovePublicKey(record.Fingerprint); err != nil {
			return err
		}
	}
	if _, err := udb.GetUser(name); err != nil {
		// Already gone, for example deleted by an administrator.
		return nil
	}
	return udb.DeleteUser(name)
}

// unusablePasswordHash returns a valid argon2id hash of a random secret that is
// never stored or shown, so password authentication fails for key-only users.
func unusablePasswordHash() (string, error) {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return "", fmt.Errorf("generate placeholder password: %w", err)
	}
	return auth.HashPassword(base64.RawStdEncoding.EncodeToString(secret))
}

// SyncConfigUsers updates the NETCONF user database from the router
// configuration; see UserDatabase.SyncConfigUsers.
func (s *SSHServer) SyncConfigUsers(users map[string]ConfigUser) error {
	if s == nil || s.userDB == nil {
		return fmt.Errorf("NETCONF user database is not open")
	}
	return s.userDB.SyncConfigUsers(users)
}
