package handoff

import (
	"strings"
	"testing"
	"time"
)

// These are ledger updates after the plan's last transition. A final
// receipt is authoritative even when the plan has no further engine ticks.
func TestNewerActionReceiptOverridesEarlierPlan(t *testing.T) {
	for _, tc := range []struct{ outcome, owner, task, change string }{
		{"success", "none", "none", "settled"},
		{"rolling_back", "pg_sage", "observe", "monitoring"},
		{"rolled_back", "operator", "verify", "reverted"},
		{"reverted", "operator", "verify", "reverted"},
		{"rollback_failed", "operator", "recover", "settled"},
	} {
		v := watching()
		stamp := at.Add(-time.Hour)
		l := v.Plan
		l.ExecutedAt, l.ActionOutcome = &stamp, tc.outcome
		l.Status, l.StepState, l.Verdict = "completed", "kept", "improved"
		got := Build("sale", v, at)
		if got.Owner != tc.owner || got.Task != tc.task || got.Change != tc.change ||
			got.ActionID != "42" || tc.outcome != "success" &&
			strings.Contains(strings.ToLower(got.Heading), "no further") {
			t.Errorf("stale plan overrode %s %+v", tc.outcome, got)
		}
	}
}

func TestFailureDoesNotImplyAnUnrecordedReversalSucceeded(t *testing.T) {
	v := watching()
	v.Plan.ActionOutcome = "rollback_failed"
	v.Plan.StepState = "reverting"
	v.Plan.Verdict = "regressed"
	got := Build("sale", v, at)
	if got.Change != "settled" || got.Owner != "operator" || got.Task != "recover" ||
		!strings.Contains(got.Heading, "rollback") {
		t.Errorf("reported in-flight after failure %+v", got)
	}
	v.Plan.ActionOutcome = "rolled_back"
	v.Plan.StepState = "failed"
	got = Build("sale", v, at)
	if got.Change != "reverted" || got.Task != "verify" {
		t.Errorf("ignored newer recovery %+v", got)
	}
	v.Plan.ActionID = nil
	if got = Build("sale", v, at); got.Change != "unknown" || got.ActionID != "" {
		t.Errorf("here-say from an unrelated outcome %+v", got)
	}
}
