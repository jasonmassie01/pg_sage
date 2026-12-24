package executor

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// A table lock must reach PostgreSQL's DDL lock_timeout. An early refusal,
// a silent preflight timeout or a lost execution receipt is not sufficient.
func TestFindingCeilingRecordsServerLockTimeout(t *testing.T) {
	pool := concDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	setupParkTable(t, ctx, pool)
	f := parkFinding()
	id := concFinding(t, pool, parkTable, f.RecommendedSQL)
	e := ceilingExecutor(pool, 500)
	block, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = block.Rollback(context.Background()) }()
	_, err = block.Exec(ctx, "LOCK TABLE public.d1_park_target IN ACCESS EXCLUSIVE MODE")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	action, err := e.Apply(ctx, e.findingIntent(f, int64(id), false, nil))
	elapsed := time.Since(start)
	if action <= 0 || elapsed > 3*time.Second || !errors.Is(err, ErrLockNotAvailable) {
		t.Fatalf("action=%d elapsed=%v err=%v", action, elapsed, err)
	}
	var failed bool
	var wait time.Duration
	err = pool.QueryRow(ctx, `SELECT a.outcome='failed' AND a.rollback_reason LIKE '%55P03%'
  AND x.state='failed' AND x.finding_id=a.finding_id AND f.acted_on_at IS NULL,
  (extract(epoch FROM x.settled_at-x.started_at)*1000000000)::bigint
  FROM sage.action_log a JOIN sage.execution_attempt x ON x.action_id=a.id
  JOIN sage.findings f ON f.id=a.finding_id WHERE a.id=$1 AND a.finding_id=$2`, action, id).
		Scan(&failed, &wait)
	if err != nil || !failed || wait <= 0 || wait > 2*time.Second {
		t.Fatalf("failed=%t server wait=%v error=%v", failed, wait, err)
	}
	t.Logf("elapsed %v, attempt to settlement %v", elapsed, wait)
}

// The authorization budget also applies to pre-effect metadata contention.
// A longer parent deadline detects a caller timeout masquerading as the cap.
func TestApprovalPreflightCeiling(t *testing.T) {
	pool := concDB(t)
	setupParkTable(t, t.Context(), pool)
	id := concFinding(t, pool, parkTable, parkFinding().RecommendedSQL)
	for _, name := range []string{"queue", "operator attempt", "cycle attempt"} {
		t.Run(name, func(t *testing.T) {
			assertApprovalWait(t, pool, id, name)
		})
	}
}

func assertApprovalWait(t *testing.T, pool *pgxpool.Pool, id int, stage string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	e := ceilingExecutor(pool, 500)
	f := parkFinding()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if stage == "queue" {
		_, err = tx.Exec(ctx, "LOCK TABLE sage.action_queue IN ACCESS EXCLUSIVE MODE")
	} else {
		_, err = tx.Exec(ctx, "SELECT id FROM sage.findings WHERE id=$1 FOR UPDATE", id)
	}
	if err != nil {
		t.Fatal(err)
	}
	var action int64
	start := time.Now()
	if stage == "operator attempt" {
		run := manualRun{executor: e, findingID: id, sql: f.RecommendedSQL}
		action, err = run.execute(ctx, ActionPolicyDecision{
			Decision: PolicyDecisionExecute, LockCeilingMS: 500,
		})
	} else {
		action, err = e.Apply(ctx, e.findingIntent(f, int64(id), false, nil))
	}
	elapsed := time.Since(start)
	timedOut := errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrLockNotAvailable)
	if action != 0 || !timedOut ||
		ctx.Err() != nil || elapsed > 2*time.Second {
		t.Fatalf("approval lock took %v, action=%d, error=%v, parent=%v",
			elapsed, action, err, ctx.Err())
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	checkNoPreflightEffect(t, pool, id)
	t.Logf("refused before execution in %v", elapsed)
}

func checkNoPreflightEffect(t *testing.T, pool *pgxpool.Pool, id int) {
	t.Helper()
	ctx := t.Context()
	var untouched bool
	err := pool.QueryRow(ctx, `
 SELECT NOT EXISTS(SELECT FROM sage.execution_attempt WHERE finding_id=$1)
  AND NOT EXISTS(SELECT FROM sage.action_log WHERE finding_id=$1)
  AND reloptions IS NULL FROM pg_class WHERE oid='public.d1_park_target'::regclass`, id).
		Scan(&untouched)
	if err != nil || !untouched {
		t.Fatalf("preflight issued an effect: %t, %v", untouched, err)
	}
}

// A slow, optional pg_stat_statements baseline must not spend the much longer
// DDL timeout or fabricate zero latency. Required evidence still fails closed.
func TestBoundedHealthSnapshotDoesNotInventLatency(t *testing.T) {
	pool := concDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	mustExec(t, pool, ctx, `CREATE EXTENSION IF NOT EXISTS pg_stat_statements`)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	_, err = tx.Exec(ctx, "LOCK TABLE public.pg_stat_statements IN ACCESS EXCLUSIVE MODE")
	if err != nil {
		t.Fatal(err)
	}
	e := ceilingExecutor(pool, 500)
	start := time.Now()
	state := e.approvalSnapshot(ctx, ActionPolicyDecision{LockCeilingMS: 500}, []int64{101})
	elapsed := time.Since(start)
	ids, ok := state["target_queryids"].([]int64)
	if state["health_snapshot_timed_out"] != true || state["mean_exec_time_ms"] != nil ||
		elapsed > 2*time.Second || ctx.Err() != nil || !ok || len(ids) != 1 || ids[0] != 101 {
		t.Fatalf("baseline=%+v elapsed=%v parent=%v", state, elapsed, ctx.Err())
	}
}
