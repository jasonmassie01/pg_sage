package schema

import (
	"strings"
	"testing"
)

// DDL serialization and invalid values are exercised by the migration
// runner and the transactional answer tests in store.
func TestChangeAnswerStep(t *testing.T) {
	step := pinnedMigration(t, 217, "ddlChangeAnswer")
	for _, fragment := range []string{"sage.change_answer", "SET LOCAL lock_timeout",
		"database_name", "queue_id", "withdrawn_at", "'not_now','never'", "sql_sha256"} {
		if !strings.Contains(step.sql, fragment) {
			t.Errorf("change answer migration omitted %q", fragment)
		}
	}
}
