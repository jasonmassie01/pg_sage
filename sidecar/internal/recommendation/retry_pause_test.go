package recommendation

import "testing"

// Concurrency is exercised by the existing Propose race tests. The timeout
// applies to an abandoned head only, never to a harmful, reverted change.
func TestAbandonedCooldownCreatesFreshReview(t *testing.T) {
	pool, ctx := requireDB(t)
	s := NewStore(pool)
	p := proposal(t, ctx, pool, uniqueDB(t), sqlA, inverseA)
	first := mustPropose(t, ctx, s, p).Recommendation
	set := func(state string, days int) {
		t.Helper()
		_, err := pool.Exec(ctx, `UPDATE sage.recommendation
			SET state=$2, updated_at=now()-make_interval(days=>$3) WHERE id=$1`,
			first.ID, state, days)
		if err != nil {
			t.Fatal(err)
		}
	}
	set("reverted", 30)
	if got := mustPropose(t, ctx, s, p); got.Outcome != OutcomeHeld {
		t.Fatalf("retried a harmful change: %+v", got)
	}
	set("abandoned", 6)
	if got := mustPropose(t, ctx, s, p); got.Outcome != OutcomeHeld {
		t.Fatalf("ignored the pause: %+v", got)
	}
	set("abandoned", 8)
	next := mustPropose(t, ctx, s, p)
	if next.Outcome != OutcomeCreated || next.Recommendation.ID == first.ID ||
		next.Recommendation.ApprovedAt != nil || next.Recommendation.AttemptCount != 0 {
		t.Fatalf("expected a new unapproved recommendation: %+v", next)
	}
}
