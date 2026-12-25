package bridge_test

import "testing"

// The proposal is the plan's approval binding. Deleting review telemetry must
// not silently turn it into an ordinary plan. The lifecycle test exercises
// concurrency and retries separately, this checks both ownership edges.
func TestReviewProposalRetention(t *testing.T) {
	f := review(t)
	f.recommendation(t, "optimizer")
	link := f.propose(t)
	ctx := t.Context()
	count := func(want int) {
		t.Helper()
		var got int
		err := f.Pool.QueryRow(ctx, `SELECT count(*) FROM sage.review_proposal
 WHERE run_id=$1 AND plan_id=$2 AND plan_hash=$3`, f.id, link.PlanID, link.PlanHash).Scan(&got)
		if err != nil || got != want {
			t.Fatalf("proposal rows %d, want %d: %v", got, want, err)
		}
	}
	count(1)
	res, err := f.Pool.Exec(ctx, `DELETE FROM sage.review_run WHERE id=$1`, f.id)
	if err != nil || res.RowsAffected() != 1 {
		t.Fatalf("delete stale investigation: %v %v", res, err)
	}
	count(1)
	res, err = f.Pool.Exec(ctx, `DELETE FROM sage.plan WHERE id=$1`, link.PlanID)
	if err != nil || res.RowsAffected() != 1 {
		t.Fatalf("delete parent plan: %v %v", res, err)
	}
	count(0)
	f.assertIdle(t, 0)
}
