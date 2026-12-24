package gitops

import (
	"maps"
	"testing"
)

// The fake code host never contacts a repository. A missing fingerprint, a
// revised change and a late close must all leave the queued decision open.
func TestApprovalRejectClosedPR(t *testing.T) {
	for _, cause := range []string{"revised", "expired", "missing"} {
		t.Run(cause, func(t *testing.T) {
			f := newPRFixture(t)
			id := f.queueChange(t, "ANALYZE public.orders", "safe")
			f.sync(t)
			want := PRStateSuperseded
			switch cause {
			case "expired":
				f.now = f.row(t, id).ExpiresAt
				want = PRStateExpired
			case "revised":
				if _, err := f.pool.Exec(t.Context(), `UPDATE sage.action_queue
					SET rollback_sql = 'SELECT 2' WHERE id = $1`, id); err != nil {
					t.Fatal(err)
				}
			case "missing":
				if _, err := f.pool.Exec(t.Context(), `UPDATE sage.approval_prs
					SET card_hash = '' WHERE queue_id = $1`, id); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.host.ClosePR(t.Context(), prRepo, 1); err != nil {
				t.Fatal(err)
			}
			f.sync(t)
			f.sync(t)
			rec := f.row(t, id)
			audits := f.audits(t, id)
			status, by := f.status(t, id)
			if status != "pending" || by != 0 || rec.State != want || rec.DecidedAt == nil ||
				!maps.Equal(audits, map[string]int{PRStateOpen: 1, want: 1}) {
				t.Fatalf("queue %s actor %d, PR %s, audits %v", status, by, rec.State, audits)
			}
		})
	}
}

func TestApprovalRejectPREarlierQueueExpiry(t *testing.T) {
	f := newPRFixture(t)
	id := f.queueChange(t, "ANALYZE public.invoices", "safe")
	f.sync(t)
	// A deadline may be shortened independently of the durable content hash.
	if _, err := f.pool.Exec(t.Context(), `UPDATE sage.action_queue
		SET expires_at = $1 WHERE id = $2`, f.now, id); err != nil {
		t.Fatal(err)
	}
	if err := f.host.ClosePR(t.Context(), prRepo, 1); err != nil {
		t.Fatal(err)
	}
	f.sync(t)
	state := f.row(t, id).State
	status, by := f.status(t, id)
	if state != PRStateExpired || status != "pending" || by != 0 {
		t.Fatalf("shortened queue deadline resulted in %s, queue %s, actor %d", state, status, by)
	}
}
