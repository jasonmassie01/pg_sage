package outcomes

import (
	"context"
	"testing"
	"time"
)

func TestActivityPlanRecoveryUsesItsOwnReceipt(t *testing.T) {
	p := outcomesDB(t, "activity_plan")
	now := time.Now().UTC().Truncate(time.Second)
	at := now.Add(-time.Hour)
	a, plan := seedApprovedPlanStep(t, p)
	exec(t, p, `UPDATE sage.action_log SET executed_at=$1 WHERE id=$2`, at.Add(-time.Hour), a)
	exec(t, p, `UPDATE sage.plan_step SET state='reverting', verdict='regressed',
		verdict_at=$1 WHERE plan_id=$2`, at, plan)
	receipt := func(to, hash string, minutes int) {
		t.Helper()
		exec(t, p, `INSERT INTO sage.plan_event
			(plan_id,step_id,kind,plan_hash,actor,detail,created_at)
			SELECT plan_id,id,'step_reverted',repeat($2,64),'test',
			jsonb_build_object('to',$3::text),$4 FROM sage.plan_step WHERE plan_id=$1`,
			plan, hash, to, at.Add(time.Duration(minutes)*time.Minute))
	}
	receipt("reverting", "a", 1)
	receipt("reverted", "b", 2)
	q := ActivityQuery{Now: now, After: at}
	r := activityRead(t, p, q)
	if len(r.Rows) != 1 || len(r.Outstanding) != 1 || r.Rows[0].RecoveredAt != nil ||
		r.Rows[0].RollbackState != RollbackInProgress ||
		!r.Rows[0].ActivityAt.Equal(at.Add(time.Minute)) {
		t.Fatalf("a start or another plan hash cleared harm: %+v", r)
	}
	exec(t, p, `UPDATE sage.plan_step SET state='reverted' WHERE plan_id=$1`, plan)
	receipt("reverted", "a", 3)
	receipt("reverted", "b", 4)
	r = activityRead(t, p, q)
	if len(r.Rows) != 1 || r.Partial || len(r.Outstanding) != 0 ||
		r.Rows[0].RecoveredAt == nil || !r.Rows[0].RecoveredAt.Equal(at.Add(3*time.Minute)) ||
		r.Rows[0].ActivityKind != "recovery" || r.Rows[0].RollbackState != RollbackRolledBack {
		t.Fatalf("missed confirmed recovery or used wrong timestamp: %+v", r)
	}
}

func TestActivityInclusiveSinceAndExclusiveAfter(t *testing.T) {
	p := outcomesDB(t, "activity_edges")
	now := time.Now().UTC().Truncate(time.Second)
	at := now.Add(-time.Hour)
	a := action(t, p, at, "vacuum", "monitoring", "")
	b := action(t, p, at.Add(-time.Hour), "analyze", "verification_expired", "")
	exec(t, p, "UPDATE sage.action_log SET measured_at=$1 WHERE id=$2", at, b)
	r := activityRead(t, p, ActivityQuery{Now: now, Since: time.Hour})
	if r.Partial || len(r.Rows) != 2 || r.Rows[0].ActionID != b || r.Rows[1].ActionID != a ||
		r.Rows[0].Verdict != VerdictExpired || r.Rows[0].ActivityKind != "verdict" ||
		r.Rows[1].ActivityKind != "executed" || !r.Coverage.From.Equal(at) || r.Since != "1h" {
		t.Fatalf("exact duration boundary or expiry omitted: %+v", r)
	}
	r = activityRead(t, p, ActivityQuery{Now: now, After: at})
	if r.Partial || len(r.Rows) != 0 || len(r.Outstanding) != 0 {
		t.Fatalf("replayed already-seen events: %+v", r)
	}
	if _, err := ReadActivity(context.Background(), nil, "orders", ActivityQuery{}); err == nil {
		t.Fatal("missing reader indistinguishable from an empty ledger")
	}
}

func TestActivityWatermarkFollowsOldestWriter(t *testing.T) {
	now := time.Now().UTC()
	old := now.Add(-20 * time.Minute)
	q := ActivityQuery{Now: now}
	if got := activityThrough(q.Now, now.Add(time.Minute), &old); !got.Before(old) {
		t.Errorf("source with open transaction advanced cursor to %v past %v", got, old)
	}
	for _, clock := range []time.Time{now.Add(-time.Hour), now, now.Add(time.Hour)} {
		got := activityThrough(q.Now, clock, nil)
		if !got.Before(now) || !got.Before(clock) {
			t.Errorf("must overlap request and source, got %v from %v, %v", got, now, clock)
		}
	}
}
