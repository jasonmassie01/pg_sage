package auth

import (
	"errors"
	"strings"
	"testing"
)

// No shared references or background jobs. The CLI integration suite also
// exercises concurrent insertions against a real, bootstrapped database.
func TestPrepareUserDeclinesInvalidInput(t *testing.T) {
	for _, tc := range []struct{ email, password, role, reason string }{
		{"a@example.com", "", RoleAdmin, "policy"},
		{"a@example.com", "1234567", RoleViewer, "policy"},
		{"a@example.com", strings.Repeat("界", 25), RoleAdmin, "policy"},
		{"  ", "12345678", RoleAdmin, "email required"},
		{"a@example.com", "12345678", "root", "invalid role"},
	} {
		insert, err := PrepareUser(tc.email, tc.password, tc.role)
		if insert != nil || err == nil {
			t.Fatalf("invalid input for %s produced an insert or no error", tc.reason)
		}
		if tc.reason == "policy" {
			if !errors.Is(err, ErrPasswordPolicy) {
				t.Fatal("missing password policy error")
			}
		} else if !strings.Contains(err.Error(), tc.reason) {
			t.Fatalf("missing validation detail %s", tc.reason)
		}
	}
}
