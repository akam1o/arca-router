package config

import "strings"

// Login classes are the Junos names of the built-in user roles.
var loginClasses = [][2]string{
	{"super-user", "admin"},
	{"operator", "operator"},
	{"read-only", "read-only"},
}

// LoginClassForRole returns the login class that grants a role.
func LoginClassForRole(role string) string {
	for _, class := range loginClasses {
		if class[1] == role {
			return class[0]
		}
	}
	return role
}

// RoleForLoginClass returns the role granted by a login class.
func RoleForLoginClass(class string) (string, bool) {
	for _, known := range loginClasses {
		if known[0] == class {
			return known[1], true
		}
	}
	return "", false
}

// PasswordPromptStatement is the authentication statement that makes the
// interactive CLI ask for a password. It is never stored.
const PasswordPromptStatement = "plain-text-password"

// IsPasswordPrompt reports whether a set path asks for a user's password to
// be prompted for.
func IsPasswordPrompt(path []string) bool {
	return len(path) == 6 && path[0] == "system" && path[1] == "login" && path[2] == "user" &&
		path[4] == "authentication" && path[5] == PasswordPromptStatement
}

var sshKeyStatements = []string{"ssh-ed25519", "ssh-ecdsa", "ssh-rsa", "ssh-dsa"}

// SSHKeyStatement returns the authentication statement that holds a public key
// of this type. Keys of an unrecognised type are kept under ssh-rsa.
func SSHKeyStatement(key string) string {
	for _, field := range strings.Fields(key) {
		algorithm := strings.TrimPrefix(field, "sk-")
		switch {
		case strings.HasPrefix(algorithm, "ssh-ed25519"):
			return "ssh-ed25519"
		case strings.HasPrefix(algorithm, "ecdsa-sha2-"):
			return "ssh-ecdsa"
		case algorithm == "ssh-rsa":
			return "ssh-rsa"
		case algorithm == "ssh-dss":
			return "ssh-dsa"
		}
	}
	return "ssh-rsa"
}

func isSSHKeyStatement(word string) bool {
	for _, statement := range sshKeyStatements {
		if statement == word {
			return true
		}
	}
	return false
}
