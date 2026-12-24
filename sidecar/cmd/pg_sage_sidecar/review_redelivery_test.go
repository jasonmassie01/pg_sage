package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture"
)

// Lose the last coordinator receipt after the bridge has committed.
// Two new leaders must find the same pending plan, even without a model.
func TestRepeatedReviewDeliveryAfterCommit(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	rt := reviewRuntime(t, ctx, "pilot_redelivery", true)
	pool := rt.spec.Pool
	if err := schema.MigrateConfigSchema(ctx, pool); err != nil {
		t.Fatal(err)
	}
	rt.spec.Name = pool.Config().ConnConfig.Database
	rt.cfg.Review.DeepReview.Enabled = true
	rt.cfg.Review.DeepReview.ProposalsEnabled = true
	rt.cfg.Review.ModelPass = "off"
	pilotfixture.Seed(t, pool)
	_, err := pool.Exec(ctx, `CREATE FUNCTION public.block_ack() RETURNS trigger AS $$
 BEGIN RAISE EXCEPTION 'lost proposal acknowledgement'; END $$ LANGUAGE plpgsql;
 CREATE TRIGGER block_ack BEFORE INSERT ON sage.review_stage_run FOR EACH ROW
 WHEN (NEW.stage='proposal') EXECUTE FUNCTION public.block_ack()`)
	if err != nil {
		t.Fatal(err)
	}
	runScheduledPilot(t, ctx, rt)
	v, err := coordinator.Latest(ctx, pool, rt.spec.Name)
	if err != nil || v == nil || v.Plan == nil || v.Plan.Status != "proposed" || v.Usage.Runs != 0 {
		t.Fatalf("missing durable plan: %+v %v", v, err)
	}
	if _, err = pool.Exec(ctx, "DROP TRIGGER block_ack ON sage.review_stage_run"); err != nil {
		t.Fatal(err)
	}
	replayDecision(t, ctx, rt, v)
}

func replayDecision(t *testing.T, ctx context.Context, rt *databaseRuntime, v *coordinator.View) {
	t.Helper()
	var wg sync.WaitGroup
	for _, name := range []string{"leader_a", "leader_b"} {
		c := rt.deepCoordinator()
		c.Owner = name
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := c.Resume(ctx); err != nil {
				t.Errorf("redeliver: %v", err)
			}
		}()
	}
	wg.Wait()
	var ok bool
	err := rt.spec.Pool.QueryRow(ctx, `SELECT
  (SELECT count(*)=1 FROM sage.plan) AND NOT EXISTS(SELECT FROM sage.action_queue)
  AND NOT EXISTS(SELECT FROM sage.execution_attempt)
  AND (SELECT count(*)=1 FROM sage.review_stage_run WHERE run_id=$1
   AND stage='proposal' AND state='done' AND output::text=$2::bigint::text)
  AND (SELECT message <> 'no changes proposed' FROM sage.review_plan WHERE run_id=$1)
  AND EXISTS (SELECT FROM sage.plan WHERE id=$2 AND plan_hash=$3 AND status='proposed')`,
		v.RunID, v.Plan.PlanID, v.Plan.PlanHash).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("decision not uniquely recoverable: %v %v", ok, err)
	}
}
