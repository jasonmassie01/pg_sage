package schema

import (
	"strings"
	"testing"
)

// v2.6.1's budget reservation index follows the T7 perf gate. Its SQL builds the partial
// investigation index through the checked index loop. No concurrent access
// test: the step is a constant string (the bootstrap lock serializes it).
func TestBudgetReservationStep_FollowsPerfGateAndBuildsThePartialIndex(t *testing.T) {
	steps := trancheSevenMigrations()
	i := indexOfStep(steps, "ddlBudgetReservationIndexes")
	if i < 1 {
		t.Fatal("missing budget migration")
	}
	last := steps[i]
	if last[0] != "ddlBudgetReservationIndexes" || last[1] != ddlBudgetReservationIndexes() {
		t.Fatalf("tranche seven contains %s, want ddlBudgetReservationIndexes", last[0])
	}
	if steps[i-1][0] != "ddlIntegrationPerfIndexes" {
		t.Fatalf("ddlBudgetReservationIndexes follows %s, want ddlIntegrationPerfIndexes",
			steps[i-1][0])
	}
	all := migrationSteps()
	want := []string{"ddlReviewPackHold", "ddlInboxDatabaseSeen", "ddlQueueFindingID",
		"ddlPlanActionOrdinals", "ddlGuardReleaseScope"}
	requireMigrationOrder(t, all, 207, want...)
	sql := ddlBudgetReservationIndexes()
	for _, want := range []string{"idx_sre_budget_investigation",
		"sage.sre_budget_reservations", "(deployment_id, database_id, investigation_id)",
		"WHERE investigation_id IS NOT NULL", "pg_stat_progress_create_index"} {
		if !strings.Contains(sql, want) {
			t.Errorf("ddlBudgetReservationIndexes lacks %q:\n%s", want, sql)
		}
	}
}
