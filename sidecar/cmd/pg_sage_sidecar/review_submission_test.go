package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture"
	"github.com/pg-sage/sidecar/internal/verify"
)

// No operator constructs the plan. The store tests race duplicate submissions.
func TestScheduledPilotQueuesOneHumanPlan(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	rt := reviewRuntime(t, ctx, "scheduled_submission", true)
	pool := rt.spec.Pool
	if err := schema.MigrateConfigSchema(ctx, pool); err != nil {
		t.Fatal(err)
	}
	rt.spec.Name = pool.Config().ConnConfig.Database
	cfg := rt.cfg
	cfg.Review.DeepReview.Enabled = true
	cfg.Review.DeepReview.ProposalsEnabled = true
	cfg.Review.ModelRuns = 1
	cfg.Trust.Level = "advisory"
	cfg.Verify.WindowMinutes = 5
	cfg.Safety.DDLTimeoutSeconds = 60
	attachReviewProvider(t, rt)
	pilotfixture.Seed(t, pool)
	runScheduledPilot(t, ctx, rt)
	v, err := coordinator.Latest(ctx, pool, rt.spec.Name)
	if err != nil || v == nil || v.Plan == nil || v.Plan.Status != "proposed" ||
		v.Plan.ActionID != nil ||
		v.Plan.QueueID != nil || v.Plan.PlanHash == v.Plan.Revision || v.Plan.Revision == "" {
		t.Fatalf("no pending decision %+v %v", v, err)
	}
	if v.Usage.Runs != 1 || v.Usage.PricedRuns != 0 || v.Usage.CostUSD != nil {
		t.Fatalf("unpriced model evidence %+v", v.Usage)
	}
	if err = rt.deepCoordinator().Resume(ctx); err != nil {
		t.Fatal(err)
	}
	var clean bool
	err = pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM sage.plan)=1
 AND NOT EXISTS(SELECT FROM sage.action_queue) AND NOT EXISTS(SELECT FROM sage.execution_attempt)
 AND to_regclass('public.pilot_ops_region') IS NULL`).Scan(&clean)
	if err != nil || !clean {
		t.Fatalf("before approval clean=%t %v", clean, err)
	}
	checkReviewTrace(t, v)
	exerciseReviewPlan(t, rt, v)
}

func exerciseReviewPlan(t *testing.T, rt *databaseRuntime, v *coordinator.View) {
	ctx := t.Context()
	db, pool := rt.spec.Name, rt.spec.Pool
	p, err := changeplan.NewStore(pool).Get(ctx, v.Plan.PlanID)
	if err != nil || p.Origin != changeplan.OriginGenerator || len(p.Steps) != 1 {
		t.Fatalf("proposal %+v %v", p, err)
	}
	pilotApproval(t, rt, v)(p)
	now := time.Now()
	engine := pilotfixture.Engine(t, pool, rt.cfg, db, &now)
	tick := func() {
		if err := engine.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	tick()
	p, err = changeplan.NewStore(pool).Get(ctx, p.ID)
	if err != nil || len(p.Steps) != 1 || p.Steps[0].Runtime.State != changeplan.StateExecuted {
		t.Fatalf("approved plan %+v %v", p, err)
	}
	s := p.Steps[0].Runtime
	if s.ExecutedAt == nil || s.ActionLogID == nil {
		t.Fatalf("missing execution receipt %+v", s)
	}
	pilotfixture.Measurements(t, pool, *s.ExecutedAt)
	now = s.ExecutedAt.Add(35 * time.Minute)
	tick()
	err = verify.NewOutcomeStore(pool).RecordVerdict(ctx, verify.Outcome{
		ActionLogID: *s.ActionLogID, Verdict: verify.OutcomeImproved, Reason: "generic test measurement"})
	if err != nil {
		t.Fatal(err)
	}
	tick()
	tick()
	got, err := coordinator.Latest(ctx, pool, db)
	if err != nil || got == nil || got.Plan == nil || got.Plan.Status != "completed" ||
		got.Plan.ActionID == nil || *got.Plan.ActionID != *s.ActionLogID ||
		got.Plan.Verdict != "improved" ||
		!json.Valid(got.Plan.Measurement) || got.Plan.PlanID != v.Plan.PlanID {
		t.Fatalf("missing linked result %+v %v", got, err)
	}
}
