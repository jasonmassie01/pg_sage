package outcomes

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

func TestActivityUnsettledAttemptFencesASecondReversal(t *testing.T) {
	p := outcomesDB(t, "activity_attempt")
	now := time.Now().UTC().Truncate(time.Second)
	seen := now.Add(-time.Hour)
	a := action(t, p, seen.Add(-time.Hour), "create_index", "success", "DROP INDEX i")
	at := seen.Add(time.Minute)
	attempt := id(t, p, `INSERT INTO sage.execution_attempt (database_name, content_hash,
		idempotency_key, operation, inverse, pre_state, effect_kind, source_action_id,
		started_at) VALUES ('orders','test','test','SECRET','', '{}', 'recovery',$1,$2)
		RETURNING id`, a, at)
	q := ActivityQuery{Now: now, After: seen}
	for _, state := range []string{"indeterminate", "executed_but_unrecorded"} {
		exec(t, p, `UPDATE sage.execution_attempt SET state=$1 WHERE id=$2`, state, attempt)
		r := activityRead(t, p, q)
		if len(r.Rows) != 1 || len(r.Outstanding) != 1 || r.Rows[0].ActionID != a ||
			r.Rows[0].RecoveredAt != nil || r.Rows[0].RollbackState != RollbackInProgress ||
			r.Rows[0].ActivityKind != "recovery" || !r.Rows[0].ActivityAt.Equal(at) ||
			r.Rows[0].RollbackCandidate || !strings.Contains(r.Rows[0].Reason, "inspect") {
			t.Fatalf("ambiguous %s recovery escaped: %+v", state, r)
		}
	}
	done := at.Add(time.Minute)
	exec(t, p, `UPDATE sage.execution_attempt SET state='recorded', action_id=$1,
		settled_at=$2 WHERE id=$3`, a, done, attempt)
	exec(t, p, `UPDATE sage.action_log SET outcome='rolled_back',measured_at=$1 WHERE id=$2`,
		done, a)
	r := activityRead(t, p, q)
	if r.Partial || len(r.Rows) != 1 || len(r.Outstanding) != 0 ||
		r.Rows[0].RecoveredAt == nil || !r.Rows[0].RecoveredAt.Equal(done) {
		t.Fatalf("settled recovery still outstanding: %+v", r)
	}
}

func TestActivityNeverReversibleAndUnexpectedTime(t *testing.T) {
	p := outcomesDB(t, "activity_never")
	now := time.Now().UTC().Truncate(time.Second)
	at := now.Add(-time.Hour)
	// The regression monitor uses rollback_skipped when no inverse was stored.
	a := action(t, p, at, "analyze", "rollback_skipped", "\t ")
	exec(t, p, `UPDATE sage.action_log SET measured_at=$1 WHERE id=$2`, at.Add(time.Minute), a)
	activityVerdict(t, p, a, at.Add(2*time.Minute), "regressed")
	r := activityRead(t, p, ActivityQuery{Now: now})
	if r.Partial || len(r.Outstanding) != 1 ||
		r.Outstanding[0].RollbackState != RollbackNotReversible ||
		!strings.Contains(r.Outstanding[0].Reason, "no direct rollback") {
		t.Fatalf("an irreversible action cannot be retried: %+v", r)
	}
	activityVerdict(t, p, a, now.Add(time.Hour), "regressed")
	r = activityRead(t, p, ActivityQuery{Now: now})
	if !r.Partial || !r.Coverage.Missed || len(r.Outstanding) != 1 {
		t.Fatalf("future verdict allowed acknowledgement or hid harm: %+v", r)
	}
}

func TestActivityMergeCoverageAndErrorCaps(t *testing.T) {
	now := time.Now().UTC()
	q := ActivityQuery{Now: now, Limit: 2}
	r := NewActivity(q)
	for i, db := range []string{"alpha", "beta", "gamma"} {
		p := NewActivity(q)
		p.Coverage.Through = now.Add(-time.Duration(i+1) * time.Minute)
		row := ActivityRow{Row: Row{Database: db}, ActivityAt: now.Add(time.Duration(i) * time.Minute)}
		p.Rows, p.Outstanding = []ActivityRow{row}, []ActivityRow{row}
		r.Add(p)
	}
	c := r.Coverage
	if !r.Partial || len(r.Rows) != 2 || r.Rows[0].Database != "gamma" ||
		r.Outstanding[1].Database != "beta" || !r.Truncated || !r.OutstandingTruncated ||
		c.Read != 3 || c.Requested != 3 || !c.Through.Equal(now.Add(-3*time.Minute)) {
		t.Fatalf("fleet read lost bounds or weak source: %+v", r)
	}
	r = NewActivity(q)
	for i := 0; i < 51; i++ {
		r.Unread("offline", "not connected")
	}
	r.Add(NewActivity(q))
	if len(r.Errors) != 50 || r.Coverage.Requested != 52 || r.Coverage.Read != 1 || !r.Partial {
		t.Fatalf("lost unread databases: %+v", r.Coverage)
	}
}

func TestActivityCorruptMeasurementsCannotBreakJSON(t *testing.T) {
	v := math.Inf(1)
	r := ActivityRow{Row: Row{SavedHours: &v, Expected: &Effect{ChangePct: math.NaN()},
		Measured: &Effect{Metric: strings.Repeat("m", 10000)}}}
	r.boundEffects()
	if b, err := json.Marshal(r); err != nil || len(b) > 1000 || r.SavedHours != nil ||
		r.Expected != nil || r.Measured != nil || r.MeasuredReason == "" {
		t.Fatalf("unsupported values still exposed: JSON length %d, err %v", len(b), err)
	}
}

func TestActivityDecisionTimeAndVerdictCannotComeFromDifferentJudges(t *testing.T) {
	p := outcomesDB(t, "activity_chronology")
	now := time.Now().UTC().Truncate(time.Second)
	hour := func(h int) time.Time { return now.Add(time.Duration(h-12) * time.Hour) }
	a, plan := seedApprovedPlanStep(t, p)
	exec(t, p, `UPDATE sage.action_log SET executed_at=$1 WHERE id=$2`, hour(7), a)
	verdict(t, p, a, "improved", measured42, "")
	exec(t, p, `UPDATE sage.action_outcome SET decided_at=$1 WHERE action_log_id=$2`, hour(8), a)
	exec(t, p, `UPDATE sage.plan_step SET verdict='inconclusive', verdict_at=$1 WHERE plan_id=$2`,
		hour(9), plan)
	check := func(at time.Time, want string, measured bool) {
		t.Helper()
		r := activityRead(t, p, ActivityQuery{Now: now, After: at.Add(-time.Minute)})
		if r.Partial || len(r.Rows) != 1 || len(r.Outstanding) != 0 {
			t.Fatalf("missing %s decision: %+v", want, r)
		}
		v := r.Rows[0]
		if !v.ActivityAt.Equal(at) || v.DecidedAt == nil || !v.DecidedAt.Equal(at) ||
			v.Verdict != want || (v.Measured != nil) != measured ||
			(!measured && v.MeasuredReason == "") {
			t.Fatalf("decision at %v must be %s, measured=%v: %+v", at, want, measured, v)
		}
	}
	check(hour(9), VerdictInconclusive, false)
	exec(t, p, `UPDATE sage.action_outcome SET decided_at=$1 WHERE action_log_id=$2`, hour(10), a)
	check(hour(10), VerdictImproved, true)
	exec(t, p, `UPDATE sage.action_log SET outcome='verification_expired', measured_at=$1
		WHERE id=$2`, hour(11), a)
	check(hour(11), VerdictExpired, false)
}

func TestActivityConflictingStepHistoryNeverCertifiesRecovery(t *testing.T) {
	p := outcomesDB(t, "activity_conflict")
	now := time.Now().UTC().Truncate(time.Second)
	at := now.Add(-time.Hour)
	a, plan := seedApprovedPlanStep(t, p)
	exec(t, p, `UPDATE sage.action_log SET executed_at=$1 WHERE id=$2`, at.Add(-time.Hour), a)
	exec(t, p, `UPDATE sage.plan_step SET state='reverted', verdict='regressed',
		verdict_at=$1 WHERE plan_id=$2`, at, plan)
	// This event names another contract. It cannot prove recovery of this action.
	exec(t, p, `INSERT INTO sage.plan_event
		(plan_id,step_id,kind,plan_hash,actor,detail,created_at)
		SELECT plan_id,id,'step_reverted',repeat('b',64),'test','{"to":"reverted"}',$2
		FROM sage.plan_step WHERE plan_id=$1`, plan, at.Add(time.Minute))
	r := activityRead(t, p, ActivityQuery{Now: now})
	if !r.Partial || !r.Coverage.Missed || len(r.Outstanding) != 1 ||
		r.Outstanding[0].RollbackState == RollbackRolledBack ||
		r.Outstanding[0].RecoveredAt != nil {
		t.Fatalf("foreign receipt retired outstanding harm: %+v", r)
	}
	exec(t, p, `UPDATE sage.plan_step SET state='failed' WHERE plan_id=$1`, plan)
	r = activityRead(t, p, ActivityQuery{Now: now})
	if !r.Partial || !r.Coverage.Missed || len(r.Outstanding) != 1 ||
		r.Outstanding[0].RollbackState != RollbackFailed {
		t.Fatalf("a verdict time was mistaken for a recovery timestamp: %+v", r)
	}
	exec(t, p, `UPDATE sage.plan_step SET state='halted' WHERE plan_id=$1`, plan)
	// A duplicate link is malformed. It is not proof of a clean later decision.
	exec(t, p, `INSERT INTO sage.plan_step (plan_id, ordinal, kind, metric,
		expected_direction, expected_source, deadline_minutes, on_improved, on_no_change,
		on_regressed, on_inconclusive, on_expired, action_log_id, verdict, verdict_at) VALUES
		($1, 2, 'action', 'blocks_per_call', 'down', 'hypopg', 60, 'keep', 'keep',
		'revert_step', 'halt_ask', 'halt_ask', $2, 'improved', $3)`, plan, a, at.Add(time.Minute))
	r = activityRead(t, p, ActivityQuery{Now: now})
	if !r.Partial || !r.Coverage.Missed || len(r.Outstanding) != 1 || len(r.Rows) != 1 ||
		r.Outstanding[0].Verdict != VerdictRegressed || r.Outstanding[0].ActionID != a ||
		r.Outstanding[0].RollbackCandidate {
		t.Fatalf("a duplicate link hid the adverse evidence: %+v", r)
	}
}
