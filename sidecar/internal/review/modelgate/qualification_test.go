package modelgate

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/review/reviewtest"
	"github.com/pg-sage/sidecar/internal/review/scorecard"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

func TestQualificationRequiresDecidedOutcomes(t *testing.T) {
	for _, tc := range []struct{ model, gen, reverts int }{
		{1, 1, 1}, {49, 50, 49}, {50, 49, 50}, {50, 50, 0}, {50, 50, 49},
	} {
		e := passing()
		e.ModelImproved = p(tc.model, tc.model)
		e.GeneratorImproved = p(tc.gen, tc.gen)
		e.ModelReverts = p(0, tc.reverts)
		v := EvaluateM1(e, DefaultThresholds())
		require.False(t, v.Eligible)
		require.Contains(t, v.Reason, "decided")
	}
	e := passing()
	e.Reviews = p(1, 1)
	e.ModelImproved = p(1, 1)
	e.GeneratorImproved = p(1, 1)
	e.ModelReverts = p(0, 1)
	th := DefaultThresholds()
	th.MinReviews = 1
	require.False(t, EvaluateM1(e, th).Eligible, "wide Wilson intervals")
}

func TestQualificationGroupsDecisionsByIndependentReview(t *testing.T) {
	r := review(1, done("m1"), true)
	c := scorecard.Counts{Accepted: 50, Improved: 50, Decided: 50, Proposed: 50}
	r.ByOrigin["model"], r.ByOrigin["generator"] = c, c
	reviews := []scorecard.Review{r, r}
	for i := int64(2); i <= 50; i++ {
		run := done("m1")
		run.ID = i
		reviews = append(reviews, scorecard.Review{Run: run})
	}
	e := EvidenceFor(reviews, "m1", DefaultThresholds())
	require.Equal(t, 50, e.Reviews.K)
	require.Equal(t, p(1, 1), e.ModelImproved)
	require.Equal(t, p(1, 1), e.GeneratorImproved)
	require.False(t, EvaluateM1(e, DefaultThresholds()).Eligible)
}

func TestQualificationRevokesOnChangedEvidenceWithinTick(t *testing.T) {
	pool, ctx := livePool(t)
	seedReviews(t, ctx, pool, mix{n: 50, genImproved: 50, modelImproved: 50,
		modelOnly: true, model: "m1"})
	g := newGate(pool)
	evaluate(t, ctx, g, "m1", tick0)
	row, err := g.Approve(ctx, latestRow(t, ctx, pool, RuleM1), "admin")
	require.NoError(t, err)
	require.Equal(t, StateGranted, row.Verdict)
	seedReviews(t, ctx, pool, mix{n: 2, genImproved: 2, modelReverted: 2,
		modelOnly: true, model: "m1"})
	res := evaluate(t, ctx, g, "m1", tick0)
	require.Equal(t, StateRevoked, res.M1State)
	require.False(t, authority(t, ctx, pool, "m1"))
}

func TestQualificationDoesNotPoolActionClasses(t *testing.T) {
	pool, ctx := livePool(t)
	seedReviews(t, ctx, pool, mix{n: 49, genImproved: 49, modelImproved: 49,
		modelOnly: true, model: "m1"})
	_, err := reviewtest.SeedReview(ctx, pool, reviewtest.Review{Database: "shop",
		Models: []string{"m1"}, Steps: []reviewtest.Outcome{
			{Origin: "model", Ref: "m1", ActionType: "analyze", Accepted: true, Verdict: "improved"},
			{Origin: "generator", Ref: "maintenance", ActionType: "analyze",
				Accepted: true, Verdict: "improved"},
		}})
	require.NoError(t, err)
	res := evaluate(t, ctx, newGate(pool), "m1", tick0)
	require.Equal(t, StateNotEligible, res.M1State)
	require.True(t, strings.Contains(res.M1.Reason, "action"))
}

func TestQualificationApprovalRejectsStaleOrRegressedEvidence(t *testing.T) {
	pool, ctx := livePool(t)
	seedReviews(t, ctx, pool, mix{n: 50, genImproved: 50, modelImproved: 50,
		modelOnly: true, model: "m1"})
	g := newGate(pool)
	evaluate(t, ctx, g, "m1", tick0)
	id := latestRow(t, ctx, pool, RuleM1)
	_, err := pool.Exec(ctx, `UPDATE sage.review_gate SET evaluated_at=now()-interval '61 minutes'
 WHERE id=$1`, id)
	require.NoError(t, err)
	_, err = g.Approve(ctx, id, "admin")
	require.True(t, errors.Is(err, ErrStale))
	pending, err := g.Pending(ctx)
	require.NoError(t, err)
	require.Empty(t, pending)
	evaluate(t, ctx, g, "m1", tick0.Add(time.Hour))
	id = latestRow(t, ctx, pool, RuleM1)
	seedReviews(t, ctx, pool, mix{n: 2, genImproved: 2, modelReverted: 2,
		modelOnly: true, model: "m1"})
	_, err = g.Approve(ctx, id, "admin")
	require.True(t, errors.Is(err, ErrStale))
	require.False(t, authority(t, ctx, pool, "m1"))
}

// Exercise the configured maximum through G-M1 itself, with newer irrelevant
// model passes hiding every qualifying review from the dashboard's window.
func TestQualificationTenThousandIndependentOutcomes(t *testing.T) {
	pool, ctx := livePool(t)
	_, err := pool.Exec(ctx, `WITH runs AS (
 INSERT INTO sage.review_run(database_name,kind,rubric_version,status,finished_at)
 SELECT 'shop','review','pg_sage-rubric/1','done',now() FROM generate_series(1,10000)
 RETURNING id), models AS (
 INSERT INTO sage.review_model_run(run_id,attempt,role,model,prompt_version,pack_hash,
 output_sha256,status) SELECT id,1,'rank','m1','review-03a/1',$1,$1,'done' FROM runs),
 plans AS (INSERT INTO sage.plan (goal,origin,origin_ref,status,plan_hash,created_by)
 SELECT 'fixture','model',id::text,'running',$1,'review' FROM runs
 RETURNING id,origin_ref::bigint AS run_id), link AS (
 INSERT INTO sage.review_plan(run_id,plan_id,plan_hash) SELECT run_id,id,$1 FROM plans),
 steps AS (INSERT INTO sage.plan_step(plan_id,ordinal,kind,action_type,proposed_sql,
 metric,expected_direction,expected_source,deadline_minutes,on_improved,on_no_change,
 on_regressed,on_inconclusive,on_expired,state,attempt,executed_at,verdict)
 SELECT id,n,'action','analyze','ANALYZE t','time_per_call','down','none',60,
 'keep','keep','revert_step','keep','keep','kept',1,now(),'improved'
 FROM plans CROSS JOIN generate_series(1,2) n RETURNING id,plan_id,ordinal)
 INSERT INTO sage.plan_step_origin(step_id,plan_id,run_id,origin,origin_ref)
 SELECT s.id,p.id,p.run_id,CASE WHEN ordinal=1 THEN 'model' ELSE 'generator' END,
 CASE WHEN ordinal=1 THEN 'm1' ELSE 'maintenance' END
 FROM steps s JOIN plans p ON p.id=s.plan_id`, reviewtest.Hex64)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `WITH runs AS (INSERT INTO sage.review_run
 (database_name,kind,rubric_version,status,finished_at)
 SELECT 'shop','review','pg_sage-rubric/1','done',now() FROM generate_series(1,2001)
 RETURNING id)
 INSERT INTO sage.review_model_run(run_id,attempt,role,model,prompt_version,pack_hash,
 output_sha256,status) SELECT id,1,'rank','other','review-03a/1',$1,$1,'done' FROM runs`,
		reviewtest.Hex64)
	require.NoError(t, err)
	g := newGate(pool)
	g.opts.Thresholds.MinReviews = 10000
	res := evaluate(t, ctx, g, "m1", tick0)
	require.Equal(t, p(10000, 10000), res.Evidence.ModelImproved)
	require.Equal(t, p(10000, 10000), res.Evidence.GeneratorImproved)
	require.Equal(t, []string{"analyze"}, res.Scope.Actions)
	require.Equal(t, StatePending, res.M1State)
	require.False(t, authority(t, ctx, pool, "m1"))
}

func TestQualificationSmallConfiguredWindowCanAccumulatePrecision(t *testing.T) {
	pool, ctx := livePool(t)
	seedReviews(t, ctx, pool, mix{n: 1, genImproved: 1, modelImproved: 1,
		modelOnly: true, model: "m1"})
	g := newGate(pool)
	g.opts.Thresholds.MinReviews = 1
	res := evaluate(t, ctx, g, "m1", tick0)
	require.Equal(t, StateNotEligible, res.M1State)
	seedReviews(t, ctx, pool, mix{n: 49, genImproved: 49, modelImproved: 49,
		modelOnly: true, model: "m1"})
	res = evaluate(t, ctx, g, "m1", tick0)
	require.Equal(t, StatePending, res.M1State)
	require.Equal(t, []string{"create_index"}, res.Scope.Actions)
	require.Equal(t, 1, res.Evidence.ModelOnlyAccepted.N, "G-M2 still uses the operator window")
}
