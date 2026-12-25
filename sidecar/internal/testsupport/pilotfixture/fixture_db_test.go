package pilotfixture

import (
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	cp "github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/review/rubric"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture/seed"
)

func TestMain(m *testing.M) {
	os.Exit(testdb.Run(m.Run, "internal/testsupport/pilotfixture"))
}

func TestOperatorDecisionIsSeparateAndMeasuredOnce(t *testing.T) {
	ctx := t.Context()
	p := testdb.Pool(t)
	if err := schema.Bootstrap(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := schema.MigrateConfigSchema(ctx, p); err != nil {
		t.Fatal(err)
	}
	seed.Operator(t, p)
	Seed(t, p)
	cfg := config.DefaultConfig()
	cfg.Review.DeepReview.Enabled = true
	cfg.Review.DeepReview.ProposalsEnabled = false
	cfg.Trust.Level = "advisory"
	cfg.Safety.DDLTimeoutSeconds = 60
	cfg.Verify.WindowMinutes = 5
	c := &coordinator.Coordinator{Pool: p, Config: cfg, Owner: "fixture",
		Platform: "postgres", Version: "17"}
	var run int64
	err := p.QueryRow(ctx, `INSERT INTO sage.review_run
 (database_name,kind,rubric_version,status,finished_at)
 VALUES(current_database(),'review','v1','done',now()) RETURNING id,database_name`).
		Scan(&run, &c.Database)
	if err != nil {
		t.Fatal(err)
	}
	if err = c.Run(ctx, rubric.Outcome{RunID: run}); err != nil {
		t.Fatal(err)
	}
	view, err := coordinator.ByID(ctx, p, c.Database, run)
	if err != nil || view == nil || view.RunID != run || view.Plan != nil {
		t.Fatalf("expected an advisory investigation without a plan: %+v %v", view, err)
	}
	var approved int64
	id := ApproveAndMeasure(t, p, cfg, c.Database, view, func(plan cp.Plan) {
		checkBeforeCallback(t, c, view, plan)
		approved = approveTwice(t, cp.NewStore(p), plan)
	})
	checkIndependentResult(t, c, run, id, approved)
}

func checkBeforeCallback(t *testing.T, c *coordinator.Coordinator, v *coordinator.View, p cp.Plan) {
	t.Helper()
	ctx := t.Context()
	query := []int64{-9223372036854775807}
	if p.ID <= 0 || p.Origin != cp.OriginPerson || p.Status != cp.StatusProposed ||
		p.PlanHash == v.Discovery.Pilot.Revision || cp.PlanHash(p) != p.PlanHash ||
		p.PackHash != v.Pack || !slices.Equal(p.Scope.QueryIDs, query) || len(p.Steps) != 1 ||
		!slices.Equal(p.Steps[0].TargetQueryIDs, query) || p.Steps[0].ProposedSQL != seed.DDL ||
		p.Steps[0].RollbackSQL != seed.DropDDL {
		t.Fatalf("the independent plan lost its evidence or exact query: %+v", p)
	}
	if _, err := cp.NewStore(c.Pool).Approve(ctx, p.ID, p.PlanHash, 0); err == nil ||
		!strings.Contains(err.Error(), "no approver") {
		t.Fatalf("accepted a hash without an operator: %v", err)
	}
	var idle bool
	err := c.Pool.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM sage.plan_approval)
 AND NOT EXISTS(SELECT FROM sage.execution_attempt)
 AND NOT EXISTS(SELECT FROM sage.action_log)
 AND NOT EXISTS(SELECT FROM sage.action_queue)
 AND to_regclass('public.pilot_ops_region') IS NULL`).Scan(&idle)
	if err != nil || !idle {
		t.Fatalf("work began before callback: %t %v", idle, err)
	}
}

// Duplicate delivery of the exact human decision must not duplicate the receipt.
func approveTwice(t *testing.T, store *cp.Store, p cp.Plan) int64 {
	t.Helper()
	var wg sync.WaitGroup
	var decisions [2]cp.Approval
	var failures [2]error
	for i := range decisions {
		wg.Go(func() {
			decisions[i], failures[i] = store.Approve(t.Context(), p.ID, p.PlanHash, 7)
		})
	}
	wg.Wait()
	for i, d := range decisions {
		if failures[i] != nil || d.ID <= 0 || d.ID != decisions[0].ID ||
			d.PlanID != p.ID || d.ApproverUserID != 7 || d.PlanHash != p.PlanHash {
			t.Fatalf("duplicate delivery produced inconsistent approvals: %+v %v", decisions, failures)
		}
	}
	return decisions[0].ID
}

func checkIndependentResult(t *testing.T, c *coordinator.Coordinator, run, plan, approval int64) {
	t.Helper()
	ctx := t.Context()
	var match bool
	err := c.Pool.QueryRow(ctx, `WITH results AS (
 SELECT detail #> '{measurement,targets,-9223372036854775807}' AS target
 FROM sage.plan_event WHERE plan_id=$1)
 SELECT EXISTS(SELECT FROM results WHERE (target #>> '{before,samples}')::int >= 30
 AND (target #>> '{after,samples}')::int >= 30
 AND (target #>> '{before,time_per_call_ms}')::numeric=2.5
 AND (target #>> '{after,time_per_call_ms}')::numeric=1
 AND (target->>'change_pct')::numeric=-60 AND NOT target?'breach')
 AND (SELECT count(*)=1 AND bool_and(id=$2 AND plan_id=$1) FROM sage.plan_approval)
 AND (SELECT count(*)=1 FROM sage.action_log)
 AND (SELECT count(*)=1 FROM sage.action_queue)
 AND (SELECT count(*)=1 FROM sage.execution_attempt)
 AND NOT EXISTS(SELECT FROM sage.review_proposal)`, plan, approval).Scan(&match)
	if err != nil || !match {
		t.Fatalf("expected one effect with two measured windows: %t %v", match, err)
	}
	receipt, err := coordinator.ByID(ctx, c.Pool, c.Database, run)
	if err != nil || receipt == nil || receipt.Plan != nil || receipt.RunID != run {
		t.Fatalf("operator plan was misattributed to the pilot: %+v %v", receipt, err)
	}
}
