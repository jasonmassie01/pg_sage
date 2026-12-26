package checkup

import (
	"testing"
	"time"
)

// An issue of a rule family belongs to its check. As a check of its own it
// was counted twice, and the check it belongs to did not link to it. Build is
// a pure function: no concurrent access or database tests.
func TestAnIssueOfARuleFamilyIsCountedOnce(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	receipts := map[string]Receipt{}
	for _, s := range Specs() {
		receipts[s.ID] = Receipt{State: "success", At: now.Add(-time.Minute),
			Expires: now.Add(time.Hour)}
	}
	base := Build(Input{Now: now, Receipts: receipts})
	for category, check := range map[string]string{
		"agent_posture:AP-03":           "rls_exposure",
		"agent_posture:AP-15":           "public_grants",
		"schema_lint:lint_serial_usage": "serial_usage",
	} {
		got := Build(Input{Now: now, Receipts: receipts, Issues: []Issue{
			{ID: "finding:shop:" + category, Title: "Something", Category: category}}})
		if got.ToFix != base.ToFix+1 || got.OK != base.OK-1 {
			t.Errorf("%s: %d to fix, %d ok; without it %d and %d", category, got.ToFix, got.OK,
				base.ToFix, base.OK)
		}
		found := false
		for _, a := range got.Areas {
			for _, c := range a.Checks {
				found = found || c.ID == check && c.State == "to_fix" && len(c.Issues) == 1
			}
		}
		if !found {
			t.Errorf("%s is not part of the check %s", category, check)
		}
	}
	other := Build(Input{Now: now, Receipts: receipts, Issues: []Issue{
		{ID: "finding:shop:new", Title: "Something", Category: "agent_posture:AP-99"}}})
	if other.ToFix != base.ToFix+1 || other.OK != base.OK {
		t.Errorf("an unknown rule: %d to fix, %d ok, want a check of its own",
			other.ToFix, other.OK)
	}
	for _, a := range other.Areas {
		for _, c := range a.Checks {
			if c.ID == "issue:finding:shop:new" && a.ID != "safety" {
				t.Errorf("an unknown access rule stands under %s, want safety", a.ID)
			}
		}
	}
}
