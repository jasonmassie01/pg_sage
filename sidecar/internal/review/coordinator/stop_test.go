package coordinator

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// Fail one downstream receipt, then race two attempts to settle the same claim.
// Both the original cause and a storage refusal must be distinguishable.
func TestReviewFailureReceiptsAtomic(t *testing.T) {
	c, id := fixture(t)
	ctx := t.Context()
	e, err := c.claim(ctx, id)
	if err != nil || e == nil {
		t.Fatalf("claim unavailable: %v", err)
	}
	e.Phase = "evidence pack"
	if err = e.stage(ctx, time.Now(), "discovery", "done", "steady", 2); err != nil {
		t.Fatal(err)
	}
	_, err = c.Pool.Exec(ctx, `ALTER TABLE sage.review_stage_run
 ADD CONSTRAINT reject_proposal CHECK(stage <> 'proposal')`)
	if err != nil {
		t.Fatal(err)
	}
	err = e.fail(ctx, context.DeadlineExceeded)
	var dbErr *pgconn.PgError
	if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &dbErr) ||
		dbErr.Code != "23514" || dbErr.ConstraintName != "reject_proposal" {
		t.Fatalf("lost original error or receipt failure: %v", err)
	}
	v, err := ByID(ctx, c.Pool, c.Database, id)
	if err != nil || v == nil || v.State != "investigating" || len(v.Stages) != 1 ||
		v.Stages[0].Name != "discovery" || v.Stages[0].Reason != "steady" {
		t.Fatalf("partial settlement escaped rollback: %+v %v", v, err)
	}
	_, err = c.Pool.Exec(ctx, "ALTER TABLE sage.review_stage_run DROP CONSTRAINT reject_proposal")
	if err != nil {
		t.Fatal(err)
	}
	checkFailureRace(t, e)
}

func checkFailureRace(t *testing.T, e *episode) {
	t.Helper()
	ctx := t.Context()
	done := make(chan error, 2)
	for range 2 {
		go func() { done <- e.fail(ctx, context.DeadlineExceeded) }()
	}
	a, b := <-done, <-done
	if errors.Is(a, ErrFence) == errors.Is(b, ErrFence) ||
		!errors.Is(a, context.DeadlineExceeded) || !errors.Is(b, context.DeadlineExceeded) {
		t.Fatalf("expected exactly one lost claim: %v, %v", a, b)
	}
	v, err := ByID(ctx, e.Pool, e.Database, e.RunID)
	if err != nil || v == nil || v.State != "failed" || v.Plan != nil ||
		v.Reason != "episode time limit reached" {
		t.Fatalf("terminal review: %+v %v", v, err)
	}
	assertStageFields(t, v, "pack", map[string]any{"error_class": "timeout", "retryable": true})
	assertStageFields(t, v, "proposal", map[string]any{
		"skip_code": "upstream_failure", "phase": "evidence pack",
	})
}

func TestReviewPolicyDriftReceipts(t *testing.T) {
	c, id := fixture(t)
	ctx := t.Context()
	e, err := c.claim(ctx, id)
	if err != nil || e == nil {
		t.Fatalf("claim unavailable: %v", err)
	}
	// No work has been reserved. A changed policy must not open a new investigation.
	e.Config.Review.DeepReview.MaxSteps++
	if err = e.execute(ctx); err != nil {
		t.Fatal(err)
	}
	v, err := ByID(ctx, c.Pool, c.Database, id)
	if err != nil || v == nil || v.State != "inconclusive" || v.Pack != "" ||
		v.RemainingCalls != e.Calls || v.RemainingTokens != e.Tokens || v.Plan != nil {
		t.Fatalf("drifted policy performed work: %+v %v", v, err)
	}
	for _, name := range []string{"discovery", "pack", "schemadebt", "model", "proposal"} {
		assertStageFields(t, v, name, map[string]any{
			"skip_code": "policy_changed", "phase": "policy",
		})
	}
}
