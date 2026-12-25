package executor

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/store"
)

// RunApprovedAction accepts a reference to a durable person decision. A
// pending card and a fabricated approval must not reach the effect.
func approveEffectCard(t *testing.T, e *Executor, q store.QueuedAction,
	user int) store.QueuedAction {
	t.Helper()
	ctx := t.Context()
	if run, err := e.RunApprovedAction(ctx, q, user); err == nil || run.ActionLogID != 0 {
		t.Fatalf("accepted pending card %d: %+v, %v", q.ID, run, err)
	}
	fake := q
	fake.Status, fake.DecidedBy = "approved", &user
	if run, err := e.RunApprovedAction(ctx, fake, user); err == nil || run.ActionLogID != 0 {
		t.Fatalf("accepted invented approval for %d: %+v, %v", q.ID, run, err)
	}
	approved, err := store.NewActionStore(e.pool).Approve(ctx, q.ID, user)
	if err != nil || approved == nil || approved.DecidedBy == nil || *approved.DecidedBy != user {
		t.Fatalf("person approval for %d: %+v, %v", q.ID, approved, err)
	}
	return *approved
}

func approveTableChange(t *testing.T, e *Executor, table, sql, inverse string) store.QueuedAction {
	t.Helper()
	q := store.NewActionStore(e.pool)
	e.WithActionStore(q, "approval")
	fid := concFinding(t, e.pool, table, sql)
	id, err := e.proposeForApproval(t.Context(), fid, analyzer.Finding{Category: "optimizer",
		ObjectIdentifier: "public." + table, ActionRisk: "moderate",
		RecommendedSQL: sql, RollbackSQL: inverse}, nil)
	if err != nil || id <= 0 {
		t.Fatalf("queued proposal = %d, %v", id, err)
	}
	item, err := q.GetByID(t.Context(), id)
	if err != nil || item == nil || item.Status != "pending" {
		t.Fatalf("pending = %+v, %v", item, err)
	}
	return approveEffectCard(t, e, *item, 1)
}

const effectIndexSQL = "CREATE INDEX CONCURRENTLY ix_orders_a ON public.orders(a)"
const effectDropSQL = "DROP INDEX CONCURRENTLY IF EXISTS public.ix_orders_a"

func TestEffectApprovalTargetsPhysicalObject(t *testing.T) {
	ctx, pool := t.Context(), concDB(t)
	e := concExecutor(t, pool, 5000)
	mustExec(t, pool, ctx, "CREATE TABLE public.orders(a int,b int)")
	idx := approveTableChange(t, e, "orders", effectIndexSQL, effectDropSQL)
	st := approveTableChange(t, e, "orders", statsSQL, statsRollback)
	mustExec(t, pool, ctx, "DROP TABLE public.orders; CREATE TABLE public.orders(a int,b int)")
	for _, item := range []store.QueuedAction{idx, st} {
		if item.PreconditionHash == "" {
			t.Errorf("approval %d lost object precondition", item.ID)
		}
		got, err := e.RunApprovedAction(ctx, item, 1)
		if !errors.Is(err, errTargetChanged) || got.ActionLogID != 0 {
			t.Errorf("replayed approval %d on replacement table: %+v, %v", item.ID, got, err)
		}
	}
	assertNoAttempt(t, pool)
}

func TestEffectPlanPreflightUnderLease(t *testing.T) {
	ctx, pool := t.Context(), concDB(t)
	e := concExecutor(t, pool, 5000)
	mustExec(t, pool, ctx, "CREATE TABLE public.orders(a int,b int)")
	fid := concFinding(t, pool, "orders", effectIndexSQL)
	stop := errors.New("review evidence changed")
	calls := 0
	ctx = WithPlanPreflight(ctx, func(check context.Context) error {
		if _, ok := check.Deadline(); !ok {
			t.Error("unbounded preflight")
		}
		calls++
		return stop
	})
	id, err := e.ExecuteManual(ctx, fid, effectIndexSQL, effectDropSQL, nil)
	if id != 0 || !errors.Is(err, stop) || calls != 1 {
		t.Fatalf("plan preflight id=%d calls=%d err=%v", id, calls, err)
	}
	assertNoAttempt(t, pool)
}

func assertNoAttempt(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	var attempts, actions int
	var changed bool
	err := pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM sage.execution_attempt),
  (SELECT count(*) FROM sage.action_log),to_regclass('public.ix_orders_a') IS NOT NULL
  OR EXISTS(SELECT FROM pg_statistic_ext WHERE stxname='sage_stx_orders_ab')`).
		Scan(&attempts, &actions, &changed)
	if err != nil || changed || actions != 0 || attempts != 0 {
		t.Fatalf("preflight wrote attempts=%d actions=%d objects=%v err=%v",
			attempts, actions, changed, err)
	}
}

func TestEffectStatisticsRecoveryPreservesReplacement(t *testing.T) {
	ctx, pool := t.Context(), concDB(t)
	e := concExecutor(t, pool, 5000)
	mustExec(t, pool, ctx, `CREATE TABLE public.orders(a int,b int);
     INSERT INTO public.orders SELECT i,i FROM generate_series(1,500) g(i)`)
	item := approveTableChange(t, e, "orders", statsSQL, statsRollback)
	run, err := e.RunApprovedAction(ctx, item, 1)
	if err != nil || run.ActionLogID <= 0 {
		t.Fatalf("apply statistics = %+v, %v", run, err)
	}
	var owned bool
	err = pool.QueryRow(ctx, `SELECT al.before_state->>'created_statistics_oid'=s.oid::text
  AND a.pre_state->'effect_target'->>'present'='false' AND a.target_key IS NOT NULL
  FROM sage.action_log al JOIN sage.execution_attempt a ON a.action_id=al.id
  JOIN pg_statistic_ext s ON s.stxname='sage_stx_orders_ab' WHERE al.id=$1`,
		run.ActionLogID).Scan(&owned)
	if err != nil || !owned {
		t.Errorf("unbound statistics identity = %t, %v", owned, err)
	}
	mustExec(t, pool, ctx, statsRollback+";"+statsSQL)
	if err := e.RollbackAction(ctx, run.ActionLogID, "manual"); !errors.Is(err, errTargetChanged) {
		t.Fatalf("dropped an operator replacement: %v", err)
	}
	var n int
	err = pool.QueryRow(ctx, "SELECT count(*) FROM pg_statistic_ext WHERE stxname=$1",
		"sage_stx_orders_ab").
		Scan(&n)
	if err != nil || n != 1 {
		t.Fatalf("replacement count = %d, %v", n, err)
	}
}

func TestEffectRecoveryReceiptAndLimit(t *testing.T) {
	ctx, pool := t.Context(), concDB(t)
	e := concExecutor(t, pool, 5000)
	mustExec(t, pool, ctx, `CREATE TABLE public.orders(a int,b int);
     INSERT INTO public.orders SELECT i,i FROM generate_series(1,500) g(i)`)
	fid := concFinding(t, pool, "orders", statsSQL)
	id, err := e.ExecuteManual(ctx, fid, statsSQL, statsRollback, nil)
	if err != nil || id <= 0 {
		t.Fatalf("statistics id=%d err=%v", id, err)
	}
	if err := e.RollbackAction(ctx, id, "requested"); err != nil {
		t.Fatal(err)
	}
	var settled bool
	err = pool.QueryRow(ctx, `SELECT a.state='recorded' AND a.operation=$2 AND a.action_id=al.id
   AND a.settled_at IS NOT NULL AND a.pre_state->'effect_target'->>'present'='true'
   AND al.outcome='rolled_back' AND al.rollback_reason LIKE '%ANALYZE%not restored%'
   AND NOT EXISTS (SELECT FROM pg_statistic_ext WHERE stxname='sage_stx_orders_ab')
   FROM sage.execution_attempt a JOIN sage.action_log al ON a.source_action_id=al.id
   WHERE al.id=$1 AND a.effect_kind='recovery'`, id, statsRollback).Scan(&settled)
	if err != nil || !settled {
		t.Fatalf("statistics recovery receipt=%v err=%v", settled, err)
	}
}

func TestEffectLostRecoverySettlementFencesReplay(t *testing.T) {
	ctx, pool := t.Context(), concDB(t)
	e := concExecutor(t, pool, 5000)
	mustExec(t, pool, ctx, "CREATE TABLE public.orders(a int,b int)")
	fid := concFinding(t, pool, "orders", effectIndexSQL)
	id, err := e.ExecuteManual(ctx, fid, effectIndexSQL, effectDropSQL, nil)
	if err != nil || id <= 0 {
		t.Fatalf("create id=%d err=%v", id, err)
	}
	mustExec(t, pool, ctx, `CREATE FUNCTION public.fail_settle() RETURNS trigger AS $$
   BEGIN RAISE EXCEPTION 'settlement unavailable'; END $$ LANGUAGE plpgsql;
   CREATE TRIGGER fail_settle BEFORE UPDATE ON sage.execution_attempt
   FOR EACH ROW WHEN (NEW.effect_kind='recovery' AND NEW.state='recorded')
   EXECUTE FUNCTION public.fail_settle()`)
	if err := e.RollbackAction(ctx, id, "test"); !errors.Is(err, ErrExecutedButUnrecorded) {
		t.Fatalf("unrecorded recovery returned %v", err)
	}
	if exists, _ := concIndex(t, pool, "ix_orders_a"); exists {
		t.Fatal("inverse did not run")
	}
	mustExec(t, pool, ctx, "DROP TRIGGER fail_settle ON sage.execution_attempt")
	restarted := concExecutor(t, pool, 5000)
	if err := restarted.RollbackAction(ctx, id, "retry"); !errors.Is(err, ErrIndeterminate) {
		t.Fatalf("retry of unresolved recovery returned %v", err)
	}
	var unresolved int
	err = pool.QueryRow(ctx, `SELECT count(*) FROM sage.execution_attempt WHERE source_action_id=$1
  AND state='executed_but_unrecorded' AND settled_at IS NULL`, id).Scan(&unresolved)
	if err != nil || unresolved != 1 {
		t.Fatalf("unresolved recovery = %d, %v", unresolved, err)
	}
}
