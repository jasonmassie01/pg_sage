package coordinator

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/review/rubric"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture/seed"
)

// A plan is visible to operators before the coordinator records delivery.
// A replacement leader must preserve a rejection made during that gap.
func TestReviewLostProposalReceiptPreservesRejection(t *testing.T) {
	ctx := t.Context()
	c, id := pilotDatabase(t)
	seed.Operator(t, c.Pool)
	c.Config.Review.ModelPass = config.ReviewModelPassOff
	c.Config.Review.DeepReview.ProposalsEnabled = true
	before := interruptProposalReceipt(t, c, id)
	store := changeplan.NewStore(c.Pool).WithReviewPilot(true)
	if err := store.Reject(ctx, before.Plan.PlanID, "write cost", 7); err != nil {
		t.Fatal(err)
	}

	other := *c
	other.Database += "_other"
	if err := other.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if v, err := ByID(ctx, c.Pool, other.Database, id); err != nil || v != nil {
		t.Fatalf("different database could read the review: %v view=%t", err, v != nil)
	}
	checkProposalDelivery(t, c, before, 0)
	replayProposalDelivery(t, c)
	checkProposalDelivery(t, c, before, 1)
	after, err := ByID(ctx, c.Pool, c.Database, id)
	if err != nil || after == nil || after.Plan == nil || after.Plan.Status != "rejected" ||
		after.Plan.Reason != "write cost" || after.Plan.PlanID != before.Plan.PlanID ||
		after.Plan.PlanHash != before.Plan.PlanHash || after.Plan.Revision != before.Plan.Revision ||
		after.State != "concluded" || after.Revision != before.Revision || after.Pack != before.Pack ||
		after.RemainingCalls != before.RemainingCalls ||
		after.RemainingTokens != before.RemainingTokens || after.Usage.Runs != 0 {
		t.Fatalf("recovery changed the rejection, plan identity, evidence or budget: %v", err)
	}
}

func interruptProposalReceipt(t *testing.T, c *Coordinator, id int64) *View {
	t.Helper()
	ctx := t.Context()
	// This private database rejects only the stage following the bridge commit.
	_, err := c.Pool.Exec(ctx, `ALTER TABLE sage.review_stage_run
  ADD CONSTRAINT block_delivery CHECK (stage <> 'proposal')`)
	if err != nil {
		t.Fatal(err)
	}
	err = c.Run(ctx, rubric.Outcome{RunID: id})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != "block_delivery" {
		t.Fatalf("wanted a distinguishable delivery receipt failure: %v", err)
	}
	v, err := ByID(ctx, c.Pool, c.Database, id)
	if err != nil || v == nil || v.State != "concluded" || v.Revision < 1 || v.Pack == "" ||
		v.Plan == nil || v.Plan.PlanID < 1 || v.Plan.Status != "proposed" ||
		len(v.Plan.PlanHash) != 64 || v.Discovery.Pilot == nil || v.Plan.Revision == "" ||
		v.Plan.Revision != v.Discovery.Pilot.Revision || v.Usage.Runs != 0 {
		t.Fatalf("the original plan must already be visible before retry: %v", err)
	}
	checkProposalDelivery(t, c, v, 0)
	_, err = c.Pool.Exec(ctx, "ALTER TABLE sage.review_stage_run DROP CONSTRAINT block_delivery")
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func replayProposalDelivery(t *testing.T, c *Coordinator) {
	t.Helper()
	ctx := t.Context()
	done := make(chan error, 2)
	for _, owner := range []string{"replacement-a", "replacement-b"} {
		next := *c
		next.Owner = owner
		go func() { done <- next.Resume(ctx) }()
	}
	if err := errors.Join(<-done, <-done); err != nil {
		t.Fatal(err)
	}
	// A delayed tick from the old leader cannot recreate or reopen the plan.
	if err := c.Resume(ctx); err != nil {
		t.Fatal(err)
	}
}

func checkProposalDelivery(t *testing.T, c *Coordinator, v *View, deliveries int) {
	t.Helper()
	var ok bool
	err := c.Pool.QueryRow(t.Context(), `
 SELECT count(*) FILTER (WHERE stage='proposal_request' AND state='done'
     AND attempt=$2 AND owner=$3 AND output=to_jsonb($4::text))=1
   AND count(*) FILTER (WHERE stage='proposal')=$5
   AND count(*) FILTER (WHERE stage='proposal' AND state='done'
     AND attempt=$2 AND owner=$3 AND output=to_jsonb($6::bigint))=$5
   AND (SELECT count(*) FROM sage.plan)=1
   AND (SELECT count(*) FROM sage.review_proposal)=1
   AND NOT EXISTS (SELECT FROM sage.plan_approval)
   AND NOT EXISTS (SELECT FROM sage.action_queue)
   AND NOT EXISTS (SELECT FROM sage.execution_attempt)
   AND NOT EXISTS (SELECT FROM sage.action_log)
   AND to_regclass('public.pilot_ops_region') IS NULL
 FROM sage.review_stage_run WHERE run_id=$1`, v.RunID, v.Revision, c.Owner,
		v.Plan.Revision, deliveries, v.Plan.PlanID).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("expected one inert plan and %d receipts bound to its original attempt: %v",
			deliveries, err)
	}
}
