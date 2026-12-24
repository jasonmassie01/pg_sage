package api

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/store"
)

// Pure read models, no synchronization required. Queue ownership and
// persistence are exercised by change_receipt_db_test.go.
func TestChangeReadbackUsesOutcome(t *testing.T) {
	for _, tc := range []struct{ outcome, verdict, result string }{
		{"success", "improved", "helped"}, {"success", "neutral", "no_clear_effect"},
		{"success", "", "not_measurable"}, {"verification_expired", "pending", "not_measurable"},
		{"rollback_withheld", "regressed", "undo_failed"},
	} {
		body := changeProgressBody(42, store.ChangeProgress{
			Status: "executed", Outcome: tc.outcome, Verdict: tc.verdict,
		})
		if body["run_state"] != "done" || body["result_state"] != tc.result ||
			body["result_text"] == "" || body["id"] != 42 {
			t.Fatalf("%+v => %+v", tc, body)
		}
	}
	now := time.Now()
	body := changeProgressBody(12, store.ChangeProgress{Status: "approved", Started: &now})
	if body["run_state"] != "running" || body["status"] != "executing" {
		t.Fatalf("lost active status: %+v", body)
	}
}
