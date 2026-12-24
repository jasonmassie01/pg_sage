package schema

import (
	"strings"
	"testing"
)

// The migration runner serializes schema changes. Concurrent settings writes
// and the actual constraint semantics are exercised by the store tests.
func TestPermissionStep(t *testing.T) {
	step := pinnedMigration(t, 216, "ddlPermission")
	for _, fragment := range []string{"sage.permission", "SET LOCAL lock_timeout",
		"database_name", "identity", "version", "'watch','ask','act'"} {
		if !strings.Contains(step.sql, fragment) {
			t.Errorf("permission migration omitted %q", fragment)
		}
	}
}
