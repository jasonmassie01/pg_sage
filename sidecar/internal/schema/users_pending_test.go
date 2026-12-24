package schema

import (
	"strings"
	"testing"
)

// Accounts already entitled to log in must not be enrolled as pending.
func TestWaitingIdentitiesMigration(t *testing.T) {
	step := pinnedMigration(t, 225, "ddlUsersPending")
	if !strings.Contains(step.sql, "sage.users") ||
		!strings.Contains(step.sql, "IF NOT EXISTS pending_since timestamptz") ||
		strings.Contains(step.sql, "DEFAULT") || strings.Contains(step.sql, "UPDATE") {
		t.Fatalf("existing accounts must stay unchanged: %s", step.sql)
	}
}
