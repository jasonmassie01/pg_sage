package changeplan

import (
	"strings"
	"testing"
	"time"
)

// review-03b on the engine path (holdBeforeStart -> coverageNow): under
// approve-all, a step of a model-origin plan that the model proposed (or
// that has no origin row: fail closed) stops at awaiting_approval with the
// model_origin reason and is never queued, while a generator step of the
// same plan runs at its class's trust. A live model authority (G-M1) lets
// approve-all cover the model's steps. No concurrent test here: the hold
// is read inside the engine's locked tick, which caps_db_test exercises.

// modelPlan is chain(2) proposed by model m1.
func modelPlan() Plan {
	p := chain(2, 101)
	p.Origin, p.OriginRef, p.Model = OriginModel, "review_run:1", "m1"
	return p
}

// setOrigin records who proposed step ordinal of plan p.
func (f *engineFixture) setOrigin(p Plan, ordinal int, origin, ref string) {
	f.t.Helper()
	if _, err := f.pool.Exec(f.ctx, `INSERT INTO sage.plan_step_origin (step_id, plan_id,
		origin, origin_ref) SELECT id, plan_id, $3, $4 FROM sage.plan_step
		WHERE plan_id = $1 AND ordinal = $2`, p.ID, ordinal, origin, ref); err != nil {
		f.t.Fatalf("record the origin of step %d: %v", ordinal, err)
	}
}

func TestModelHoldEngine_ModelStepAwaitsItsOwnApproval(t *testing.T) {
	f := defaultCaps(t, "model_hold")
	p := f.approved(modelPlan())
	f.setOrigin(p, 1, "generator", "indexes")
	f.setOrigin(p, 2, "model", "m1")
	got := f.runUntil(p.ID, "improved", 6)
	for range 3 {
		f.tick()
		f.clock.Add(time.Minute)
	}
	got = f.get(p.ID)
	s1, s2 := got.Steps[0].Runtime, got.Steps[1].Runtime
	if s1.State != StateKept || s2.State != StateAwaitingApproval ||
		!strings.HasPrefix(s2.StateReason, ReasonModelOrigin+":") ||
		!strings.Contains(s2.StateReason, "m1") {
		t.Fatalf("steps %+v / %+v, want the generator step kept and the model step "+
			"awaiting_approval (model_origin, m1)", s1, s2)
	}
	if f.manual.callCount() != 1 || len(f.queueItems(p.ID)) != 1 {
		t.Fatalf("%d runs, %d queue items: want only the generator step run",
			f.manual.callCount(), len(f.queueItems(p.ID)))
	}
}

func TestModelHoldEngine_StepWithoutAnOriginRowIsHeld(t *testing.T) {
	f := defaultCaps(t, "model_hold_norow")
	p := f.approved(modelPlan())
	for range 4 {
		f.tick()
		f.clock.Add(time.Minute)
	}
	s := f.get(p.ID).Steps[0].Runtime
	if s.State != StateAwaitingApproval || !strings.HasPrefix(s.StateReason,
		ReasonModelOrigin+":") || f.manual.callCount() != 0 || len(f.queueItems(p.ID)) != 0 {
		t.Fatalf("step %+v, %d runs: want awaiting_approval (model_origin) with nothing "+
			"queued", s, f.manual.callCount())
	}
}

// The engine fixture creates synthetic plans directly. Bind the same
// review run, immutable hash, and per-step provenance as review/plan.Save.
func (f *engineFixture) linkReview(p Plan) {
	f.t.Helper()
	tag, err := f.pool.Exec(f.ctx, `WITH run AS (
 INSERT INTO sage.review_run(database_name,kind,rubric_version,status,finished_at)
 VALUES('shop','review','pg_sage-rubric/1','done',now()) RETURNING id
 ), linked AS (
 INSERT INTO sage.review_plan(plan_id,run_id,plan_hash)
 SELECT $1,id,$2 FROM run RETURNING run_id)
 UPDATE sage.plan_step_origin SET run_id=(SELECT run_id FROM linked)
 WHERE plan_id=$1`, p.ID, p.PlanHash)
	if err != nil || tag.RowsAffected() != int64(len(p.Steps)) {
		f.t.Fatalf("bind review provenance to plan %d: %v %v", p.ID, tag, err)
	}
}

func TestModelHoldEngine_GrantedModelFollowsTheClassLevel(t *testing.T) {
	f := defaultCaps(t, "model_hold_granted")
	if _, err := f.pool.Exec(f.ctx, `INSERT INTO sage.review_model_authority
		(model, granted_by) VALUES ('m1', 'admin:7')`); err != nil {
		t.Fatalf("grant: %v", err)
	}
	if _, err := f.pool.Exec(f.ctx, `INSERT INTO sage.review_gate
 (model,rule,tick,verdict,reason,evidence,approved_by,approved_at)
 SELECT model,'G-M1',now(),'granted','fixture',
 '{"scope":{"database":"shop","actions":["create_index_concurrently"]}}',granted_by,granted_at
 FROM sage.review_model_authority WHERE model='m1'`); err != nil {
		t.Fatalf("approved gate: %v", err)
	}
	p := f.approved(modelPlan())
	f.setOrigin(p, 1, "model", "m1")
	f.setOrigin(p, 2, "model", "m1")
	f.linkReview(p)
	got := f.runUntil(p.ID, "improved", 12)
	if got.Status != StatusCompleted || f.manual.callCount() != 2 {
		t.Fatalf("plan %s after %d runs, want completed with both model steps run under "+
			"approve-all once m1 holds authority", got.Status, f.manual.callCount())
	}
}

func TestQualificationExecutionRequiresMatchingLiveDecision(t *testing.T) {
	f := defaultCaps(t, "grant_check")
	p := f.approved(modelPlan())
	f.setOrigin(p, 1, "model", "m1")
	f.setOrigin(p, 2, "model", "m2")
	f.linkReview(p)
	for _, tc := range []struct {
		sql       string
		firstHeld bool
	}{
		{`INSERT INTO sage.review_model_authority(model,granted_by) VALUES ('m1','admin')`, true},
		{`INSERT INTO sage.review_gate
 (model,rule,tick,verdict,reason,evidence,approved_by,approved_at)
 SELECT model,'G-M1',now(),'granted','fixture',
 '{"scope":{"database":"shop","actions":["create_statistics"]}}',granted_by,granted_at
 FROM sage.review_model_authority WHERE model='m1'`, true},
		{`UPDATE sage.review_gate SET evidence=
 '{"scope":{"database":"shop","actions":["create_index_concurrently"]}}'`, false},
		{`UPDATE sage.review_gate SET evaluated_at=now()-interval '61 minutes'`, true},
		{`UPDATE sage.review_gate SET evaluated_at=now(),approved_by='other'`, true},
		{`UPDATE sage.review_gate SET approved_by='admin'`, false},
		{`UPDATE sage.review_gate SET evidence=jsonb_set(evidence,'{scope,database}','"other"')`, true},
		{`UPDATE sage.review_gate SET evidence=jsonb_set(evidence,'{scope,database}','"shop"')`, false},
		{`UPDATE sage.review_plan SET plan_hash=repeat('0',64)`, true},
		{`UPDATE sage.review_plan rp SET plan_hash=p.plan_hash
 FROM sage.plan p WHERE p.id=rp.plan_id`, false},
		{`UPDATE sage.plan_step_origin SET run_id=NULL`, true},
		{`UPDATE sage.plan_step_origin o SET run_id=rp.run_id
 FROM sage.review_plan rp WHERE rp.plan_id=o.plan_id`, false},
		{`DELETE FROM sage.review_plan`, true},
	} {
		if _, err := f.pool.Exec(f.ctx, tc.sql); err != nil {
			t.Fatal(err)
		}
		holds, err := readModelHolds(f.ctx, f.pool, p)
		if err != nil {
			t.Fatal(err)
		}
		if (holds[p.Steps[0].ID] != "") != tc.firstHeld || holds[p.Steps[1].ID] == "" {
			t.Fatalf("after %s holds=%v want first held %v and second held", tc.sql, holds, tc.firstHeld)
		}
	}
}
