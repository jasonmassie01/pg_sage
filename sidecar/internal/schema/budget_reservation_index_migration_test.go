package schema

import (
	"strings"
	"testing"
)

// v2.6.1's budget reservation index is the last step: after the T7 perf
// gate step, and the last step every boot runs. Its SQL builds the partial
// investigation index through the checked index loop. No concurrent access
// test: the step is a constant string (the bootstrap lock serializes it).
func TestBudgetReservationStep_IsLastAndBuildsThePartialIndex(t *testing.T) {
	steps := trancheSevenMigrations()
	last := steps[len(steps)-1]
	if last[0] != "ddlBudgetReservationIndexes" || last[1] != ddlBudgetReservationIndexes() {
		t.Fatalf("tranche seven ends %s, want ddlBudgetReservationIndexes", last[0])
	}
	if steps[len(steps)-2][0] != "ddlIntegrationPerfIndexes" {
		t.Fatalf("ddlBudgetReservationIndexes follows %s, want ddlIntegrationPerfIndexes",
			steps[len(steps)-2][0])
	}
	all := migrationSteps()
	if all[len(all)-1].name != "ddlBudgetReservationIndexes" {
		t.Fatalf("migrationSteps ends %s, want ddlBudgetReservationIndexes",
			all[len(all)-1].name)
	}
	sql := ddlBudgetReservationIndexes()
	for _, want := range []string{"idx_sre_budget_investigation",
		"sage.sre_budget_reservations", "(deployment_id, database_id, investigation_id)",
		"WHERE investigation_id IS NOT NULL", "pg_stat_progress_create_index"} {
		if !strings.Contains(sql, want) {
			t.Errorf("ddlBudgetReservationIndexes lacks %q:\n%s", want, sql)
		}
	}
}
