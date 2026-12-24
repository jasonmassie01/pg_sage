package api

import (
	"github.com/pg-sage/sidecar/internal/cases"
	"testing"
)

// Pure projection. Isolated reads have no shared mutable state.
func TestIssueOrderUsesDeadlinesThenHorizonAndDailyTimeSaved(t *testing.T) {
	issue := func(name, level, due, horizon string, saved float64) cases.Case {
		c := operatorIssue("shop", name)
		d := c.Evidence[0].Detail
		d["urgency"], d["due_at"], d["horizon"] = level, due, horizon
		d["saved_ms_per_day"] = saved
		return c
	}
	rows := []cases.Case{
		issue("small", "plan", "", "this month", 2),
		issue("large", "plan", "", "this month", 7),
		issue("soon", "plan", "invalid", "this week", 0),
		issue("later", "plan", "2026-12-31T18:00:00Z", "", 20),
		issue("earlier", "plan", "2026-12-30T18:00:00Z", "", 0),
		issue("broken", "now", "", "", 0),
		issue("tidy", "tidy", "", "", 99999),
	}
	got := rankedIssues(rows)
	for i, slot := range []int{5, 4, 3, 2, 1, 0, 6} {
		if got[i].ID != rows[slot].ID {
			t.Fatalf("position %d got %s want %s", i, got[i].ID, rows[slot].ID)
		}
	}
	if len(rankedIssues(nil)) > 0 || rows[0].Evidence[0].Detail["drop_index"] != "small" {
		t.Fatal("changed the input or manufactured an issue")
	}
}
