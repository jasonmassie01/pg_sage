package outcomes

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func activityRead(t *testing.T, pool *pgxpool.Pool, q ActivityQuery) ActivityResult {
	t.Helper()
	r, err := ReadActivity(context.Background(), pool, "orders", q)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func activityVerdict(t *testing.T, pool *pgxpool.Pool, a int64, at time.Time, v string) {
	t.Helper()
	verdict(t, pool, a, v, `{"metric":"blocks_per_call","before":50,"after":75}`, "")
	exec(t, pool, `UPDATE sage.action_outcome SET decided_at=$2 WHERE action_log_id=$1`, a, at)
}

func TestActivityLateVerdictAcrossVisits(t *testing.T) {
	p := outcomesDB(t, "activity_visits")
	noon := time.Now().UTC().Truncate(time.Second)
	hour := func(h int) time.Time { return noon.Add(time.Duration(h-12) * time.Hour) }
	a := action(t, p, hour(8), "create_index", "monitoring", "DROP INDEX i")
	q := ActivityQuery{Now: noon, After: hour(10)}
	if r := activityRead(t, p, q); len(r.Rows) != 0 || len(r.Outstanding) != 0 || r.Partial {
		t.Fatalf("unchanged since 10:00: %+v", r)
	}
	activityVerdict(t, p, a, hour(11), "regressed")
	r := activityRead(t, p, q)
	c := r.Coverage
	if len(r.Rows) != 1 || len(r.Outstanding) != 1 || r.Partial || c.Missed ||
		c.Read != 1 || c.Requested != 1 || !c.From.Equal(hour(10)) ||
		!c.Through.After(hour(11)) || !c.Through.Before(noon) {
		t.Fatalf("incomplete 11:00 verdict: %+v", r)
	}
	v := r.Rows[0]
	if v.ActionID != a || v.ActionIDText != strconv.FormatInt(a, 10) || !v.Outstanding ||
		v.ActivityKind != "verdict" || v.DecidedAt == nil || !v.DecidedAt.Equal(hour(11)) ||
		!v.ActivityAt.Equal(hour(11)) || !v.ExecutedAt.Equal(hour(8)) || v.RecoveredAt != nil ||
		v.Reason == "" || v.Measured == nil || v.Measured.ChangePct != 50 ||
		v.Verdict != VerdictRegressed || v.RollbackState != RollbackAvailable {
		t.Fatalf("bad activity: %+v", v)
	}
	for _, q.After = range []time.Time{hour(11), c.Through} {
		got := activityRead(t, p, q)
		if len(got.Rows) != 0 || len(got.Outstanding) != 1 ||
			got.Outstanding[0].ActionID != a || got.Partial {
			t.Fatalf("returned early, lost harm or replayed seen decision: %+v", got)
		}
	}
	regular := read(t, p, Query{Now: noon, Since: 2 * time.Hour})
	if len(regular.Rows) != 0 || regular.Summary.Changes != 0 {
		t.Fatalf("activity changed execution accounting: %+v", regular)
	}
}

func TestActivityRecoverySupersedesOldHarm(t *testing.T) {
	p := outcomesDB(t, "activity_recovery")
	now := time.Now().UTC().Truncate(time.Second)
	a, plan := seedApprovedPlanStep(t, p)
	at := now.Add(-time.Hour)
	exec(t, p, `UPDATE sage.action_log SET executed_at=$1 WHERE id=$2`, at.Add(-time.Hour), a)
	exec(t, p, `UPDATE sage.plan_step SET state='failed', verdict='regressed',
		verdict_at=$1 WHERE plan_id=$2`, at, plan)
	activityVerdict(t, p, a, at.Add(-time.Minute), "improved")
	res := activityRead(t, p, ActivityQuery{Now: now})
	if len(res.Outstanding) != 1 || len(res.Rows) != 1 || res.Rows[0].PlanID == nil ||
		res.Rows[0].PlanIDText != strconv.FormatInt(plan, 10) || res.Rows[0].FindingID == nil ||
		res.Rows[0].FindingIDText != strconv.FormatInt(*res.Rows[0].FindingID, 10) ||
		res.Rows[0].Origin != OriginPlan || res.Rows[0].Verdict != VerdictRegressed ||
		res.Rows[0].Measured != nil || !res.Rows[0].ActivityAt.Equal(at) ||
		res.Rows[0].RollbackState != RollbackFailed {
		t.Fatalf("stale success masked failed recovery: %+v", res)
	}
	q := ActivityQuery{Now: now, After: at}
	for _, state := range []string{"rollback_failed", "rolling_back", "rollback_skipped",
		"rollback_withheld", "rolled_back", "already_restored", "reverted"} {
		at = at.Add(time.Minute)
		exec(t, p, `UPDATE sage.action_log SET outcome=$2, measured_at=$3 WHERE id=$1`,
			a, state, at)
		r := activityRead(t, p, q)
		if len(r.Rows) != 1 || r.Partial || r.Rows[0].ActivityKind != "recovery" ||
			!r.Rows[0].ActivityAt.Equal(at) || r.Rows[0].RollbackCandidate {
			t.Fatalf("missing recovery %s: %+v", state, r)
		}
		checkRecovery(t, state, r, at)
		q.After = at
	}
	last := activityRead(t, p, q)
	if len(last.Rows) != 0 || len(last.Outstanding) != 0 || last.Partial {
		t.Fatalf("recovered harm reappeared: %+v", last)
	}
}

func checkRecovery(t *testing.T, state string, r ActivityResult, at time.Time) {
	t.Helper()
	row := r.Rows[0]
	switch state {
	case "rolled_back", "already_restored", "reverted":
		if len(r.Outstanding) != 0 || row.Outstanding || row.RollbackState != RollbackRolledBack ||
			row.RecoveredAt == nil || !row.RecoveredAt.Equal(at) {
			t.Errorf("reversal %s failed to retire harm: %+v", state, r)
		}
	default:
		if len(r.Outstanding) != 1 || !row.Outstanding || row.RollbackState != state ||
			row.RecoveredAt != nil || row.Reason == "" {
			t.Errorf("attempt %s mistaken for success: %+v", state, r)
		}
	}
}

func TestActivityHarmSurvivesPageAndHistoryBounds(t *testing.T) {
	p := outcomesDB(t, "activity_bounds")
	now := time.Now().UTC().Truncate(time.Second)
	old := now.Add(-MaxSince - time.Hour)
	a := action(t, p, old, "vacuum", "success", "  ")
	activityVerdict(t, p, a, old.Add(time.Minute), "regressed")
	exec(t, p, `INSERT INTO sage.action_log (executed_at,action_type,sql_executed,outcome)
		SELECT $1,'vacuum','VACUUM','success' FROM generate_series(1,10001)`, now)
	last := action(t, p, now, "create_index", "monitoring", "DROP INDEX i")
	action(t, p, now, "analyze", "failed", "")
	q := ActivityQuery{Now: now, Limit: 2}
	r := activityRead(t, p, q)
	if !r.Partial || !r.Truncated || r.OutstandingTruncated || len(r.Rows) != 2 ||
		r.Rows[0].ActionID != last || r.Rows[1].ActionID != last-1 || len(r.Outstanding) != 1 ||
		r.Outstanding[0].ActionID != a || r.Outstanding[0].RollbackState != RollbackNotReversible ||
		r.Outstanding[0].Reason == "" || r.Outstanding[0].RollbackCandidate {
		t.Fatalf("recent traffic displaced outstanding harm: %+v", r)
	}
	for i := 0; i < 2; i++ {
		b := action(t, p, old, "create_index", "rollback_failed", "DROP INDEX i")
		exec(t, p, "UPDATE sage.action_log SET measured_at=$1 WHERE id=$2", old.Add(time.Hour), b)
	}
	q.After = now
	r = activityRead(t, p, q)
	if !r.Partial || r.Truncated || !r.OutstandingTruncated || len(r.Outstanding) != 2 ||
		len(r.Rows) != 0 || r.Outstanding[0].ActionID <= r.Outstanding[1].ActionID {
		t.Fatalf("harm page must have its own cutoff and ordering: %+v", r)
	}
}

func TestActivityUncertainTimeDoesNotLookComplete(t *testing.T) {
	p := outcomesDB(t, "activity_time")
	now := time.Now().UTC().Truncate(time.Second)
	q := ActivityQuery{Now: now}
	for _, q.After = range []time.Time{now.Add(-MaxSince - time.Second), now.Add(time.Hour)} {
		r := activityRead(t, p, q)
		if !r.Partial || !r.Coverage.Missed || r.Coverage.From.Before(now.Add(-MaxSince)) ||
			r.Coverage.From.After(now) {
			t.Fatalf("bad coverage for %v: %+v", q, r)
		}
	}
	a := action(t, p, now.Add(-time.Hour), "vacuum", "success", "")
	verdict(t, p, a, "regressed", "{}", "")
	r := activityRead(t, p, ActivityQuery{Now: now, After: now.Add(-time.Minute)})
	if !r.Coverage.Missed || !r.Partial || len(r.Outstanding) != 1 ||
		r.Outstanding[0].DecidedAt != nil || r.Outstanding[0].ActivityKind != "executed" {
		t.Fatalf("undated harm must remain visible without inventing a decision time: %+v", r)
	}
}

func TestActivitySnapshotAndConcurrentOpenWrite(t *testing.T) {
	p := outcomesDB(t, "activity_writer")
	ctx := context.Background()
	tx, err := p.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var at time.Time
	err = tx.QueryRow(ctx, `INSERT INTO sage.action_log (action_type,sql_executed)
		VALUES ('vacuum','VACUUM') RETURNING executed_at`).Scan(&at)
	if err != nil {
		t.Fatal(err)
	}
	// PostgreSQL now() can precede visibility by much more than the overlap.
	q := ActivityQuery{Now: at.Add(time.Minute), Since: time.Hour}
	r := activityRead(t, p, q)
	if len(r.Rows) != 0 || !r.Coverage.Through.Before(at) {
		t.Fatalf("advanced past an invisible transaction: %+v", r)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	r = activityRead(t, p, ActivityQuery{After: r.Coverage.Through})
	if len(r.Rows) != 1 || !r.Rows[0].ExecutedAt.Equal(at) {
		t.Fatalf("lost committed action on next read: %+v", r)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = ReadActivity(cancelled, p, "orders", q)
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "orders") {
		t.Fatalf("lost cancellation or database: %v", err)
	}
}
