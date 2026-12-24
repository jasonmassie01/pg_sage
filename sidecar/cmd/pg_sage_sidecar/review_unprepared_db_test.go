package main

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/config"
)

// Run the actual review on a connection without server parameter descriptions.
// The fixture pool is private to one test. The leader-change cases exercise
// concurrent review ownership separately.
func unpreparedReview(t *testing.T, name string, mode pgx.QueryExecMode) *databaseRuntime {
	t.Helper()
	rt := boundaryRuntime(t, name)
	cfg := rt.spec.Pool.Config()
	cfg.ConnConfig.DefaultQueryExecMode = mode
	pool, err := pgxpool.NewWithConfig(rt.ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	rt.spec.Pool = pool
	return rt
}

func TestScheduledUnpreparedAdvice(t *testing.T) {
	for _, mode := range []pgx.QueryExecMode{
		pgx.QueryExecModeExec, pgx.QueryExecModeSimpleProtocol,
	} {
		t.Run(mode.String(), func(t *testing.T) {
			rt := unpreparedReview(t, "unprepared_advice", mode)
			rt.cfg.Review.ModelPass = config.ReviewModelPassOff
			rt.cfg.Review.DeepReview.ProposalsEnabled = false
			hits := attachReviewProvider(t, rt)
			steadyHours(t, rt)
			_, err := rt.spec.Pool.Exec(rt.ctx, "CREATE TABLE public.shipment_batches "+
				"(id integer GENERATED ALWAYS AS IDENTITY PRIMARY KEY)")
			if err != nil {
				t.Fatal(err)
			}
			v := scheduleBoundary(t, rt, 18)
			checkScheduledAdvice(t, rt, v)
			if hits.Load() != 0 {
				t.Fatal("model requested during disabled review")
			}
			noReviewEffect(t, rt)
		})
	}
}

func TestScheduledUnpreparedProposal(t *testing.T) {
	rt := unpreparedReview(t, "unprepared_proposal", pgx.QueryExecModeExec)
	v := scheduledProposal(t, rt)
	if v.Plan == nil || v.Plan.PlanHash == "" || v.Plan.ActionID != nil || v.Plan.QueueID != nil {
		t.Fatal("expected a proposed plan with a hash and no execution")
	}
	noReviewEffect(t, rt)
}
