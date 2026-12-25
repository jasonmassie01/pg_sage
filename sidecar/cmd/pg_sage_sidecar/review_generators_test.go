package main

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/pg-sage/sidecar/internal/review/coordinator"
)

// On initial analysis, each generator must report under the same active
// revision and owner. A prior attempt's duplicate cannot replace a missing
// name. Also include unexpected generators that reported a candidate count.
func requireCurrentGenerators(t *testing.T, rt *databaseRuntime, v *coordinator.View, n int) {
	t.Helper()
	names := []string{"autovacuum", "capacity", "config", "connections", "indexes",
		"planstability", "schemadebt"}
	var got []string
	var valid bool
	err := rt.spec.Pool.QueryRow(rt.ctx, `SELECT array_agg(s.stage ORDER BY s.stage),
 coalesce(bool_and((s.owner=i.owner AND s.reason='0 candidates' AND
  (s.state,s.output->>'status') IN (('done','complete'),('partial','partial'))) IS TRUE),false)
 FROM sage.review_stage_run s JOIN sage.review_investigation i USING(run_id)
 WHERE i.run_id=$1 AND i.database_name=$2 AND i.revision=$3 AND s.attempt=i.revision
 AND s.state<>'skipped' AND (s.stage=ANY($4::text[]) OR s.reason ~ '^[0-9]+ candidates$')`,
		v.RunID, rt.spec.Name, v.Revision, names).Scan(&got, &valid)
	if err != nil || !valid || !slices.Equal(got, names[:n]) {
		t.Fatalf("review %d attempt %d: generators=%v want=%v valid receipts=%v err=%v",
			v.RunID, v.Revision, got, names[:n], valid, err)
	}
	for _, name := range got {
		var current bool
		for _, s := range v.Stages {
			if s.Name == name {
				current = s.Attempt == v.Revision && (s.State == "partial" || s.State == "done")
			}
		}
		if !current {
			t.Errorf("review %d missing current %s stage on attempt %d", v.RunID, name, v.Revision)
		}
	}
}

// Discovery and the pack spend two reads. Six more permit all but schema
// debt. A partial set must never reach candidate synthesis or the model.
func TestScheduledGeneratorReadLimit(t *testing.T) {
	rt := boundaryRuntime(t, "generator_limit")
	rt.cfg.Review.DeepReview.MaxToolCalls = 8
	hits := attachReviewProvider(t, rt)
	steadyHours(t, rt)
	v := scheduleBoundary(t, rt, 18)
	requireReviewStage(t, v, "discovery", "done")
	requireReviewStage(t, v, "pack", "done")
	requireCurrentGenerators(t, rt, v, 6)
	requireStageSkips(t, v, "budget", coordinator.ErrBudget.Error(), "schemadebt",
		"candidates", "model", "decision", "experiment", "proposal")
	if v.State != "inconclusive" || v.Reason != coordinator.ErrBudget.Error() ||
		v.RemainingCalls != 0 || v.RemainingTokens != rt.cfg.Review.DeepReview.MaxTokens ||
		v.Pack == "" || v.Plan != nil || v.Usage.Runs != 0 || hits.Load() != 0 {
		t.Fatalf("partial generator set escaped its limit: run=%d state=%s remaining=%d hits=%d",
			v.RunID, v.State, v.RemainingCalls, hits.Load())
	}
	var clean bool
	err := rt.spec.Pool.QueryRow(rt.ctx, `SELECT NOT EXISTS(SELECT FROM sage.review_stage_run
 WHERE run_id=$1 AND state<>'skipped'
 AND stage IN ('schemadebt','candidates','model','experiment','decision','proposal'))
 AND NOT EXISTS(SELECT FROM sage.review_stage_run WHERE stage IN
 ('proposal_request','model_reservation','experiment_requested'))
 AND NOT EXISTS(SELECT FROM sage.review_candidate)
 AND NOT EXISTS(SELECT FROM sage.review_plan)
 AND NOT EXISTS(SELECT FROM sage.review_proposal)
 AND NOT EXISTS(SELECT FROM sage.plan)`, v.RunID).Scan(&clean)
	if err != nil || !clean {
		t.Fatalf("unexpected decision after partial generation, clean=%v err=%v", clean, err)
	}
}

func requireStageSkips(t *testing.T, v *coordinator.View, code, reason string, names ...string) {
	t.Helper()
	for _, name := range names {
		s := requireReviewStage(t, v, name, "skipped")
		var out struct {
			Code string `json:"skip_code"`
		}
		if err := json.Unmarshal(s.Output, &out); err != nil || out.Code != code ||
			s.Reason != reason || s.Attempt != v.Revision || s.Ref == "" {
			t.Fatalf("%s missing %s receipt for review %d/%d: %+v (%v)",
				name, code, v.RunID, v.Revision, s, err)
		}
	}
}
