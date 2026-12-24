package outcomes

import (
	"testing"
	"time"
)

// Real activity reads preserve rows but only completed actions carry saved hours.
// No concurrent writes here. Activity watermark races have a separate database test.
func TestDigestDecisionActivityNetCredit(t *testing.T) {
	p := outcomesDB(t, "activity_credit")
	now := time.Now().UTC()
	success := action(t, p, now.Add(-time.Hour), "create_index", "success", "DROP INDEX i")
	for _, state := range []string{"monitoring", "rolling_back", "rolled_back",
		"rollback_failed", "regressed"} {
		action(t, p, now.Add(-time.Hour), "create_index", state, "DROP INDEX i")
	}
	exec(t, p, `UPDATE sage.action_log SET toil_minutes_saved=30, measured_at=$1`,
		now.Add(-time.Minute))
	r := activityRead(t, p, ActivityQuery{Now: now})
	if len(r.Rows) != 6 {
		t.Fatalf("return all six rows including recovery, got %d", len(r.Rows))
	}
	credited := 0
	for _, a := range r.Rows {
		if a.SavedHours == nil {
			continue
		}
		credited++
		if a.RollbackState != RollbackAvailable || *a.SavedHours != 0.5 ||
			a.Outstanding || a.ActionID != success {
			t.Errorf("action %d in state %s has stale credit", a.ActionID, a.RollbackState)
		}
	}
	if credited != 1 {
		t.Fatalf("wanted one credited success, got %d", credited)
	}
}
