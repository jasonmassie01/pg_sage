package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/review/candidate"
	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/review/plan"
	"github.com/pg-sage/sidecar/internal/review/report"
)

const adviceKey = "public.shipment_batches.id"
const adviceEvidence = "schema/table/public.shipment_batches"

// A fresh integer identity has no measured sequence runway. Let the real
// catalog reader and generator produce the advice. No candidate, report,
// plan, approval or model response is installed by the test.
func TestScheduledAdviceOnlySchemaDebt(t *testing.T) {
	rt := boundaryRuntime(t, "advice_only")
	rt.cfg.Review.ModelPass = config.ReviewModelPassOff
	rt.cfg.Review.DeepReview.ProposalsEnabled = false
	hits := attachReviewProvider(t, rt)
	steadyHours(t, rt)
	_, err := rt.spec.Pool.Exec(rt.ctx, `CREATE TABLE public.shipment_batches
 (id integer GENERATED ALWAYS AS IDENTITY PRIMARY KEY)`)
	if err != nil {
		t.Fatal(err)
	}
	first := scheduleBoundary(t, rt, 18)
	checkScheduledAdvice(t, rt, first)
	if err = rt.deepCoordinator().Resume(rt.ctx); err != nil {
		t.Fatal(err)
	}

	// Only the fixture widens this key. A later review must retire the
	// signal without rewriting the original evidence or creating a step.
	_, err = rt.spec.Pool.Exec(rt.ctx, `ALTER TABLE public.shipment_batches
 ALTER COLUMN id TYPE bigint`)
	if err != nil {
		t.Fatal(err)
	}
	later := scheduleBoundary(t, rt, 19)
	requireNoChanges(t, rt, later)
	requireDeterministic(t, later, report.PassSkipped)
	old := scheduledAdmin(t, rt).read(t, first.RunID, "concluded")
	checkScheduledAdvice(t, rt, old)
	if old.Pack != first.Pack || old.Revision != first.Revision || old.RunID == later.RunID ||
		old.Pack == later.Pack || hits.Load() != 0 {
		t.Fatalf("advice replay or stale pack: runs=%d/%d requests=%d",
			old.RunID, later.RunID, hits.Load())
	}
	noReviewEffect(t, rt)
}

func checkScheduledAdvice(t *testing.T, rt *databaseRuntime, v *coordinator.View) {
	t.Helper()
	requireDeterministic(t, v, report.PassSkipped)
	if v.State != "concluded" || v.Pack == "" || v.Plan != nil || v.Discovery.Pilot != nil ||
		v.Usage.Runs != 0 || v.RemainingTokens != rt.cfg.Review.DeepReview.MaxTokens {
		t.Fatalf("expected unbilled advice only for review %d, state %s", v.RunID, v.State)
	}
	var doc struct {
		Analysis report.Report `json:"analysis"`
		Decision plan.Result   `json:"decision"`
	}
	if err := json.Unmarshal(v.Report, &doc); err != nil || len(doc.Analysis.Ranked) != 1 ||
		len(doc.Decision.Advice) != 1 || doc.Decision.RunID != v.RunID ||
		doc.Decision.Database != rt.spec.Name || len(doc.Decision.Steps) != 0 ||
		doc.Decision.Plan != nil || doc.Decision.Message != "These recommendations are advisory." {
		t.Fatalf("review %d has no scoped advice-only report: %s (%v)", v.RunID, v.Report, err)
	}
	item, advice := doc.Analysis.Ranked[0], doc.Decision.Advice[0]
	id := candidate.NewID("schemadebt", "int4_key", adviceKey, "")
	if item.CandidateID != id || item.ActionType != candidate.ActionAdvice ||
		item.Kind != "int4_key" || item.Target != adviceKey || item.Rank != 1 ||
		item.Origin != report.OriginDeterministic || item.Decision != report.DecisionKeep ||
		!slices.Equal(item.EvidenceIDs, []string{adviceEvidence}) ||
		!slices.Equal(advice.EvidenceIDs, item.EvidenceIDs) || advice.Kind != item.Kind ||
		advice.Target != item.Target || advice.OriginRef != "schemadebt" ||
		advice.Origin != plan.OriginGenerator || advice.Reason != plan.ReasonAdviceOnly ||
		!strings.Contains(advice.Detail, adviceKey) {
		t.Fatalf("unattributed deterministic advice: %+v %+v", item, advice)
	}
	checkAdviceStorage(t, rt, v, id, advice, doc.Decision.Message)
}

func checkAdviceStorage(t *testing.T, rt *databaseRuntime, v *coordinator.View,
	id string, advice plan.Advice, message string) {
	t.Helper()
	var ok bool
	err := rt.spec.Pool.QueryRow(rt.ctx, `SELECT
 (SELECT count(*)=1 FROM sage.review_candidate)
 AND (SELECT count(*)=1 FROM sage.review_advice)
 AND EXISTS(SELECT FROM sage.review_candidate c JOIN sage.review_advice a USING(run_id)
 JOIN sage.review_plan p USING(run_id)
 WHERE c.run_id=$1 AND c.candidate_id=$2 AND c.kind=a.kind AND c.target=a.target
 AND c.action_type='advice' AND c.forward_sql='' AND c.rollback_sql=''
 AND c.evidence_ids=a.evidence_ids AND a.evidence_ids=ARRAY[$3::text]
 AND c.generator='schemadebt' AND a.origin='generator' AND a.origin_ref=c.generator
 AND a.kind='int4_key' AND a.target=$4 AND a.reason='advice_only' AND a.detail=$5
 AND p.advice=1 AND p.message=$6 AND p.generator_steps=0 AND p.model_steps=0
 AND p.plan_id IS NULL AND p.plan_hash IS NULL)
 AND (SELECT count(*)=4 FROM sage.review_stage_run s
 JOIN sage.review_investigation i USING(run_id) WHERE s.run_id=$1 AND s.attempt=i.revision
 AND i.revision=$7 AND s.owner=i.owner AND (
 (s.stage='schemadebt' AND s.state IN ('partial','done') AND split_part(s.reason,' ',1)='1')
 OR (s.stage IN ('decision','candidates') AND s.state='done' AND s.output='1'::jsonb)
 OR (s.stage='model' AND s.state='skipped' AND s.output->>'skip_code'='disabled')))
 AND NOT EXISTS(SELECT FROM sage.review_model_run)
 AND NOT EXISTS(SELECT FROM sage.review_stage_run WHERE stage='model_reservation')
 AND NOT EXISTS(SELECT FROM sage.review_proposal)
 AND NOT EXISTS(SELECT FROM sage.plan)`, v.RunID, id, adviceEvidence, adviceKey,
		advice.Detail, message, v.Revision).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("review %d lost its advice, evidence or stage receipts: %v", v.RunID, err)
	}
}
