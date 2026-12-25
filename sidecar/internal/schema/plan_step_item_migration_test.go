package schema

import (
	"strings"
	"testing"
)

// The migration ledger serializes bootstrap. Execution is covered by upgradecheck's DB cases.
func TestPlanItemMigration(t *testing.T) {
	steps := migrationSteps()
	requireMigrationOrder(t, steps, 214, "ddlChangeWorker", "ddlPlanStepItem")
	for _, part := range []string{"sage.plan_step_item", "s.ordinal", "p.scope",
		"s.action_log_id", "s.state_reason", "s.proposed_sql", "s.plan_id"} {
		if !strings.Contains(steps[215].sql, part) {
			t.Fatalf("missing item journal field %q", part)
		}
	}
}
