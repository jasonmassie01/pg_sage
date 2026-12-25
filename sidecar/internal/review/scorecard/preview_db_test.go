package scorecard

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/review/reviewtest"
)

// A successful discovery call is evidence of model usage, not a decided
// model-origin action. It must neither qualify existing automation nor count
// as a missed model-only step in the automatic drop window. The dashboard
// still reports all of the runs. Reads do not share mutable application state.
func TestPreviewReviewDoesNotChangeLegacyQualification(t *testing.T) {
	pool, ctx := livePool(t)
	s := NewStore(pool)
	r := reviewtest.Review{Database: "shop", Models: []string{"model-a"}}
	authorized := seed(t, ctx, pool, r)
	for _, state := range []string{"concluded", "waiting_operator", "failed", "expired"} {
		id := seed(t, ctx, pool, r)
		_, err := pool.Exec(ctx, `INSERT INTO sage.review_investigation
   (run_id,database_name,profile,model,prompt,state,owner,lease_until,
    deadline,remaining_calls,remaining_tokens)
   VALUES($1,'shop','review_telemetry_v1','model-a','preview',$2,'worker',
    now(),now()+interval '1 day',10,500)`, id, state)
		if err != nil {
			t.Fatal(err)
		}
	}
	gate, err := s.ReadForGate(ctx, "shop", "model-a", 1, nil)
	if err != nil || gate.Reviews != 1 || gate.Truncated || len(gate.PerReview) != 1 ||
		gate.PerReview[0].Run.ID != authorized {
		t.Fatalf("preview altered eligibility: %+v %v", gate, err)
	}
	card, err := s.Read(ctx, "shop", time.Time{}, nil)
	if err != nil || card.Reviews != 5 || card.Truncated {
		t.Fatalf("dashboard lost model usage: %+v %v", card, err)
	}
}
