package api

import (
	"strings"
	"testing"
)

// api-security-02: an approval whose execution outcome is unknown, or that
// ran without its result being recorded, must not be reported as "did not
// run" or as a verified success in chat replies and PR comments.
func TestApprovalOutcomeText_AmbiguousStatuses(t *testing.T) {
	want := map[string]string{
		"indeterminate":           "may have run",
		"executed_but_unrecorded": "ran, but its result was not recorded",
	}
	for state, says := range want {
		body := unresolvedActionBody(state)
		texts := map[string]string{
			"pr":   approvalOutcomeText("orders", body),
			"chat": cardApprovalText("ops@example.com", "Create index", "orders", body),
		}
		for surface, text := range texts {
			for _, wrong := range []string{"did not run", "<nil>", "will follow"} {
				if strings.Contains(text, wrong) {
					t.Errorf("%s %s: %q says %q", surface, state, text, wrong)
				}
			}
			if !strings.Contains(text, says) || !strings.Contains(text, "execution attempt") {
				t.Errorf("%s %s: %q, want it to say %q and name the execution attempt",
					surface, state, text, says)
			}
		}
	}
}

// The definite outcomes keep their wording.
func TestApprovalOutcomeText_DefiniteStatuses(t *testing.T) {
	failed := map[string]any{"ok": false, "status": "failed", "executed": false,
		"error": "lock timeout"}
	if got := approvalOutcomeText("orders", failed); got !=
		"approved, but the change did not run: lock timeout" {
		t.Errorf("pr failed = %q", got)
	}
	if got := cardApprovalText("ops@example.com", "Create index", "orders", failed); got !=
		"Approved by ops@example.com, but the action did not run: lock timeout" {
		t.Errorf("chat failed = %q", got)
	}
	ran := map[string]any{"ok": true, "status": "approved", "executed": true,
		"verification_status": "monitoring"}
	if got := approvalOutcomeText("orders", ran); got !=
		"ran on orders (verification: monitoring)" {
		t.Errorf("pr ran = %q", got)
	}
	if got := cardApprovalText("ops@example.com", "Create index", "orders", ran); !strings.
		Contains(got, `"Create index" ran on orders (verification: monitoring)`) {
		t.Errorf("chat ran = %q", got)
	}
}
