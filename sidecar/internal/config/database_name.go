package config

import (
	"crypto/sha256"
	"fmt"
)

// MaxDatabaseNameLength is the longest database name the API selects.
const MaxDatabaseNameLength = 63

// ValidateDatabaseName refuses a database name the dashboard and every
// ?database= API could not select: only letters, digits, '_', '-' and '.',
// at most MaxDatabaseNameLength characters.
func ValidateDatabaseName(name string) error {
	switch name {
	case "":
		return fmt.Errorf("name must not be empty")
	case "all", ".", "..":
		return fmt.Errorf("database alias %q is reserved. Choose a different name", name)
	}
	valid := len(name) <= MaxDatabaseNameLength
	for _, c := range name {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '_' || c == '-' || c == '.':
		default:
			valid = false
		}
	}
	if !valid {
		return fmt.Errorf("name %q must be at most %d letters, digits, '_', '-' or '.'",
			name, MaxDatabaseNameLength)
	}
	return nil
}

// StandaloneAlias preserves selectable physical names. A physical name that
// cannot be a path segment gets a stable alias for this one-member runtime.
// Hash the original spelling so "a b" and "a/b" cannot collapse to "a_b".
// Explicit aliases are always validated, never rewritten.
func StandaloneAlias(physical string) string {
	if physical == "" {
		return "default"
	}
	if ValidateDatabaseName(physical) == nil {
		return physical
	}
	key := sha256.Sum256([]byte(physical))
	return fmt.Sprintf("standalone-%x", key[:24])
}
