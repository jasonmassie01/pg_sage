package outcomes

import (
	"testing"
	"time"
)

func TestExactPlanSurvivesHundredsOfNewActions(t *testing.T) {
	pool := outcomesDB(t, "plan_outcomes_old")
	act, plan := seedApprovedPlanStep(t, pool)
	verdict(t, pool, act, "improved", measured42, "")
	exec(t, pool, `INSERT INTO sage.action_log(executed_at,action_type,sql_executed,outcome)
  SELECT $1,'create_index','create index','success' FROM generate_series(1,501)`, testNow)
	got := read(t, pool, Query{Since: time.Hour, PlanID: plan})
	if len(got.Rows) != 1 || got.Rows[0].ActionID != act || got.Rows[0].Measured == nil ||
		got.Rows[0].Measured.ChangePct != -42 {
		t.Fatalf("exact plan read failed: %+v", got.Summary)
	}
	other := read(t, pool, Query{PlanID: plan + 1})
	if len(other.Rows) != 0 {
		t.Fatalf("wrong plan leaked %d actions", len(other.Rows))
	}
}

func TestPlanVerdictAndTargetsSurviveAGenericHealthyOutcome(t *testing.T) {
	pool := outcomesDB(t, "plan_outcome_guard")
	act, plan := seedApprovedPlanStep(t, pool)
	verdict(t, pool, act, "improved", measured42, "")
	exec(t, pool, `UPDATE sage.plan_step SET verdict='regressed' WHERE plan_id=$1`, plan)
	exec(t, pool, `INSERT INTO sage.plan_event(plan_id,step_id,kind,actor,plan_hash,detail)
   SELECT plan_id,id,'verdict','engine',repeat('a',64),
   '{"measurement":{"targets":{"101":{"breach":"time_per_call","breach_pct":28}}}}'
   FROM sage.plan_step WHERE plan_id=$1`, plan)
	got := read(t, pool, Query{PlanID: plan})
	if len(got.Rows) != 1 || got.Rows[0].Verdict != VerdictRegressed ||
		len(got.Rows[0].PlanMeasurement) == 0 {
		t.Fatalf("missing contract verdict: %+v", got)
	}
}
