package schema

import (
	"strings"
	"testing"
)

// Schema changes are serialized by the bootstrap lock. Database read/write
// and cancellation are covered by the RCA dispatch tests on PostgreSQL.
func TestMigrationIncidentNarrationAppended(t *testing.T) {
	steps := migrationSteps()
	requireMigrationOrder(t, steps, 211, "ddlGuardReleaseScope", "ddlIncidentNarration")
	sql := steps[212].sql
	if !strings.Contains(sql, "ALTER TABLE sage.incidents") ||
		!strings.Contains(sql, "ADD COLUMN IF NOT EXISTS narration jsonb") ||
		strings.Contains(sql, "NOT NULL") || strings.Contains(sql, "DEFAULT") {
		t.Fatalf("expected nullable incident narration, got %s", sql)
	}
}
