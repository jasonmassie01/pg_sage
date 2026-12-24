package change

import "testing"

// Stateless mapping. Integration and race behavior belong to the callers
// which read and settle rows in PostgreSQL.
func TestExecutionIsDistinctFromBenefit(t *testing.T) {
	for _, tc := range []struct {
		outcome, verdict, run, result string
		reversible                    bool
	}{
		{"success", "improved", "done", "helped", true},
		{"success", "neutral", "done", "no_clear_effect", true},
		{"success", "regressed", "done", "undo_failed", true},
		{"success", "pending", "done", "checking", true},
		{"success", "", "done", "not_measurable", true},
		{"unverifiable", "improved", "done", "not_measurable", true},
		{"interrupted", "", "done", "checking", true},
		{"verification_expired", "", "done", "not_measurable", true},
		{"applied_pending_restart", "", "done", "checking", true},
		{"rolling_back", "improved", "done", "checking", false},
		{"rollback_withheld", "", "done", "undo_failed", true},
		{"already_restored", "improved", "done", "undone", false},
		{"failed", "improved", "failed", "none", false},
		{"future", "improved", "unknown", "none", false},
		{"", "", "unknown", "none", false},
	} {
		got := FromAction(tc.outcome, tc.verdict)
		if got.Run != tc.run || got.Result != tc.result || got.CanUndo() != tc.reversible ||
			got.Label == "" || got.Text == "" {
			t.Errorf("%+v: %+v", tc, got)
		}
	}
}

func TestQueueStates(t *testing.T) {
	for status, want := range map[string]string{
		"pending": "waiting", "scheduled": "scheduled", "approved": "scheduled",
		"indeterminate": "unknown", "executed_but_unrecorded": "unknown", "executed": "done",
		"failed": "failed", "rejected": "cancelled", "expired": "cancelled", "blocked": "cancelled",
		"": "unknown", "bad": "unknown",
	} {
		got := FromQueue(status, false)
		if got.Run != want || got.CanUndo() || got.Label == "" {
			t.Errorf("%q => %+v", status, got)
		}
	}
	if got := FromQueue("approved", true); got.Run != "running" || got.Label != "Working" {
		t.Fatalf("a claimed approval was hidden %+v", got)
	}
}
