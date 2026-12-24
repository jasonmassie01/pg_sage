package api

import (
	"net/http"
	"strings"
	"testing"
)

// Read the same proposal twice while a different operator decides it.
// Exercise both the simple transition and the extended expiry after approval.
func TestApprovalCardBindingConcurrentDecision(t *testing.T) {
	for _, tc := range []struct {
		name, status   string
		extend, revise bool
	}{
		{"approval", "approved", false, false},
		{"work started", "approved", true, false},
		{"completed", "executed", true, false},
		{"failed", "failed", false, false},
		{"revised", "approved", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCardFixture(t)
			withCardRowHook(t, f, func() {
				tag, err := f.pool.Exec(t.Context(), `UPDATE sage.action_queue
 SET status=$2,decided_at=now(),
 expires_at=CASE WHEN $3 THEN expires_at+interval '24 hours' ELSE expires_at END,
 proposed_sql=CASE WHEN $4 THEN 'ANALYZE other' ELSE proposed_sql END
 WHERE id=$1 AND status='pending'`, f.queueID, tc.status, tc.extend, tc.revise)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("fixture transition: %v", err)
				}
			})
			h := f.router(t, operatorUser())
			code, b := cardCall(t, h, http.MethodGet, bindingCardURL(f, ""), nil)
			if code != 409 || b["card"] != nil || b["eligible"] != nil || f.executions(t) != 0 {
				t.Fatalf("expected a read-only conflict without a stale card, status=%d", code)
			}
			reason, _ := b["error"].(string)
			if tc.revise {
				if reason == "" || b["code"] == "not_pending" {
					t.Fatal("revised content treated as the same change")
				}
			} else if b["code"] != "not_pending" ||
				!strings.Contains(reason, "no longer awaiting approval") {
				t.Fatalf("lost the specific concurrent decision, code=%v reason=%q", b["code"], reason)
			}
		})
	}
}
