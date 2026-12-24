package schema

import (
	"strings"
	"testing"
)

// No concurrency in DDL definitions. The bootstrap lock serializes migrations.
// The API tests exercise the migrated table and defaults on PostgreSQL.
func TestMigrationUsersSignInAppended(t *testing.T) {
	steps := migrationSteps()
	requireMigrationOrder(t, steps, 212, "ddlIncidentNarration", "ddlUsersSignIn")
	sql := steps[213].sql
	if !strings.Contains(sql, "ALTER TABLE sage.users") ||
		!strings.Contains(sql, "ADD COLUMN IF NOT EXISTS known_clients jsonb NOT NULL DEFAULT '[]'") {
		t.Fatalf("expected an empty browser list on upgrade, got %s", sql)
	}
}
