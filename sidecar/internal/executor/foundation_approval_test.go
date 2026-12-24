package executor

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/store"
)

// A late change before effect needs a new approval. The subsequent operator
// write must survive. Concurrent attempts are covered by TestFoundationAttemptFence.
func TestFoundationConfigApprovalDrift(t *testing.T) {
	ctx := context.Background()
	pool := concDB(t)
	e := concExecutor(t, pool, 5000)
	queue := store.NewActionStore(pool)
	e.WithActionStore(queue, "approval")
	mustExec(t, pool, ctx, "CREATE TABLE public.t(id int)")
	const sql = "ALTER TABLE public.t ALTER COLUMN id SET STATISTICS 500"
	fid := concFinding(t, pool, "t", sql)
	id, err := e.proposeForApproval(ctx, fid, analyzer.Finding{Category: "plan_stability",
		ObjectIdentifier: "public.t", ActionRisk: "moderate", RecommendedSQL: sql}, nil)
	if err != nil || id <= 0 {
		t.Fatalf("proposal: %d %v", id, err)
	}
	approved, err := queue.Approve(ctx, id, 1)
	if err != nil || approved.Status != "approved" {
		t.Fatalf("approval: %+v %v", approved, err)
	}
	mustExec(t, pool, ctx, "ALTER TABLE public.t ALTER COLUMN id SET STATISTICS 220")
	run, err := e.RunApprovedAction(ctx, *approved, 1)
	if !errors.Is(err, errTargetChanged) || run.ActionLogID != 0 {
		t.Fatalf("stale approval: %+v, %v", run, err)
	}
	if v := statTarget(t, ctx, pool, "public.t", "id"); v == nil || *v != 220 {
		t.Fatalf("intervening value lost: %v", v)
	}
}

func TestFoundationRevertCardUsesLinkedAction(t *testing.T) {
	f := newRollbackGateFixture(t)
	id := insertMonitoredAction(t, f.pool, "rollback_skipped", probeRollback, "{}")
	f.e.queueRevert(f.ctx, id, probeRollback, RollbackVerdict{Reason: "test"})
	items := f.revertItems(t, id)
	if len(items) != 1 {
		t.Fatalf("pending=%+v", items)
	}
	q := store.NewActionStore(f.pool)
	if _, err := f.pool.Exec(f.ctx, "UPDATE sage.action_log SET outcome='rolled_back' WHERE id=$1",
		id); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Approve(f.ctx, items[0].ID, 1); err == nil {
		t.Fatal("stale card was approved")
	}
	if _, err := f.pool.Exec(f.ctx, `UPDATE sage.action_log SET
        outcome='verification_expired' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	a, err := q.Approve(f.ctx, items[0].ID, 1)
	if err != nil || a.Status != "approved" || *a.RevertsActionID != id {
		t.Fatalf("linked approval=%+v err=%v", a, err)
	}
}

func TestFoundationSuccessfulRevertAndSettlement(t *testing.T) {
	ctx := context.Background()
	pool := concDB(t)
	e := concExecutor(t, pool, 5000)
	mustExec(t, pool, ctx, "CREATE TABLE public.t(id int,v text); CREATE INDEX other ON public.t(v)")
	const sql = "CREATE UNIQUE INDEX CONCURRENTLY ix ON public.t(id)"
	fid := concFinding(t, pool, "t", sql)
	id, err := e.ExecuteManual(ctx, fid, sql, "DROP INDEX public.ix", nil)
	if err != nil || id <= 0 {
		t.Fatalf("create: %d, %v", id, err)
	}
	var recorded bool
	err = pool.QueryRow(ctx, `SELECT a.state='recorded' AND a.action_id=$1
        AND al.before_state->>'created_index_oid' IS NOT NULL
        FROM sage.execution_attempt a
        JOIN sage.action_log al ON al.id=a.action_id WHERE a.finding_id=$2`,
		id, fid).Scan(&recorded)
	if err != nil || !recorded {
		t.Fatalf("settlement: %v %v", recorded, err)
	}
	if err := e.RollbackAction(ctx, id, "test"); err != nil {
		t.Fatal(err)
	}
	if exists, _ := concIndex(t, pool, "ix"); exists {
		t.Fatal("new index was not reverted")
	}
	if _, valid := concIndex(t, pool, "other"); !valid {
		t.Fatal("lost unrelated index")
	}
}

// Simulate the process ending after the ledger commit but before the
// caller marks the queue row or returns a response.
func TestFoundationQueueAndLedgerCommitTogether(t *testing.T) {
	ctx := context.Background()
	pool := concDB(t)
	e := concExecutor(t, pool, 5000)
	queue := store.NewActionStore(pool)
	mustExec(t, pool, ctx, "CREATE TABLE public.t(id int)")
	const sql = "ANALYZE public.t"
	fid := concFinding(t, pool, "t", sql)
	id, err := queue.Propose(ctx, nil, fid, sql, "", "low")
	if err != nil {
		t.Fatal(err)
	}
	pending, err := queue.GetByID(ctx, id)
	if err != nil || pending.Status != "pending" {
		t.Fatalf("%+v %v", pending, err)
	}
	if run, err := e.RunApprovedAction(ctx, *pending, 1); err == nil || run.ActionLogID != 0 {
		t.Fatalf("ran without approval: %+v %v", run, err)
	}
	a, err := queue.Approve(ctx, id, 1)
	if err != nil {
		t.Fatal(err)
	}
	if run, err := e.RunApprovedAction(ctx, *a, 2); err == nil || run.ActionLogID != 0 {
		t.Fatalf("ran under an unrelated actor: %+v %v", run, err)
	}
	run, err := e.RunApprovedAction(ctx, *a, 1)
	if err != nil || run.ActionLogID <= 0 {
		t.Fatalf("approved run: %+v %v", run, err)
	}
	saved, err := queue.GetByID(ctx, id)
	if err != nil || saved.Status != "executed" || saved.ActionLogID == nil ||
		*saved.ActionLogID != run.ActionLogID {
		t.Fatalf("ledger committed without queue: %+v %v", saved, err)
	}
	if again, err := e.RunApprovedAction(ctx, *a, 1); err == nil || again.ActionLogID != 0 {
		t.Fatalf("lost response repeated the effect: %+v %v", again, err)
	}
	if actual := oneAction(t, pool, fid); actual.id != run.ActionLogID {
		t.Fatalf("ledger=%+v, run=%+v", actual, run)
	}
}

func TestFoundationResumedApprovalRequiresSameConfiguration(t *testing.T) {
	f := newRecFixture(t, autovacuumProbe2, policy.VerdictExecute)
	queue := store.NewActionStore(f.pool)
	f.exec.WithActionStore(queue, "approval")
	rec := f.propose(t)
	c, err := f.recs.FindForOperator(f.ctx, f.id, f.sql)
	if err != nil || c == nil || c.ID != rec.ID {
		t.Fatalf("proposal=%+v %v", c, err)
	}
	id, err := f.exec.proposeForApproval(f.ctx, int(f.id), f.f, c)
	if err != nil || id <= 0 {
		t.Fatalf("queue=%d err=%v", id, err)
	}
	a, err := queue.Approve(f.ctx, id, 7)
	if err != nil || a.PreconditionHash == "" {
		t.Fatalf("approval=%+v %v", a, err)
	}
	if _, err := f.pool.Exec(f.ctx, "ALTER TABLE "+pgx.Identifier{"public", f.table}.Sanitize()+
		" SET (autovacuum_vacuum_scale_factor=0.25)"); err != nil {
		t.Fatal(err)
	}
	// The worker must still check the reviewed configuration after handoff.
	if run, err := f.exec.RunApprovedAction(f.ctx, *a, 7); err == nil || run.ActionLogID > 0 {
		t.Fatalf("drifted approval ran: %+v %v", run, err)
	}
	if f.probeApplied(t) || f.actionRows(t) != 0 {
		t.Fatal("resumption bypassed catalog drift")
	}
}

func TestFoundationRecoveryRejectsModifiedIndex(t *testing.T) {
	ctx := context.Background()
	pool := concDB(t)
	e := concExecutor(t, pool, 5000)
	mustExec(t, pool, ctx, "CREATE TABLE public.t(id int)")
	const sql = "CREATE INDEX CONCURRENTLY ix ON public.t(id)"
	fid := concFinding(t, pool, "t", sql)
	id, err := e.ExecuteManual(ctx, fid, sql, "DROP INDEX public.ix", nil)
	if err != nil || id <= 0 {
		t.Fatalf("create: %d, %v", id, err)
	}
	mustExec(t, pool, ctx, "ALTER INDEX public.ix SET (fillfactor=80)")
	if err := e.RollbackAction(ctx, id, "test"); !errors.Is(err, errTargetChanged) {
		t.Fatalf("recovery ignored changed definition: %v", err)
	}
	if _, valid := concIndex(t, pool, "ix"); !valid {
		t.Fatal("lost altered index")
	}
}

func TestFoundationBackgroundRecordingFailure(t *testing.T) {
	ctx := context.Background()
	pool := concDB(t)
	e := concExecutor(t, pool, 5000)
	mustExec(t, pool, ctx, `CREATE TABLE public.t(id int);
        CREATE FUNCTION public.stop_ledger() RETURNS trigger AS $$
        BEGIN RAISE EXCEPTION 'injected ledger failure'; END $$ LANGUAGE plpgsql;
        CREATE TRIGGER stop_ledger BEFORE INSERT ON sage.action_log
        FOR EACH ROW EXECUTE FUNCTION public.stop_ledger()`)
	const sql = "ALTER TABLE public.t SET (autovacuum_vacuum_scale_factor = 0.03)"
	fid := concFinding(t, pool, "t", sql)
	f := analyzer.Finding{Category: "vacuum_tuning", ObjectIdentifier: "public.t",
		RecommendedSQL: sql, ActionRisk: "moderate"}
	intent := e.findingIntent(f, int64(fid), false, nil)
	id, err := intent.Execute(ctx, ActionPolicyDecision{})
	if id != 0 || !errors.Is(err, ErrExecutedButUnrecorded) || actionLogCount(t, pool) != 0 {
		t.Fatalf("background apply hid missing ledger: id=%d err=%v", id, err)
	}
	var effect bool
	err = pool.QueryRow(ctx, `SELECT 'autovacuum_vacuum_scale_factor=0.03'=ANY(reloptions)
        FROM pg_class WHERE oid='public.t'::regclass`).Scan(&effect)
	if err != nil || !effect {
		t.Fatalf("effect=%v err=%v", effect, err)
	}
}

func TestFoundationVerifiedRevertProtectsChangedIndex(t *testing.T) {
	f := preflightNewFixture(t)
	ctx := t.Context()
	mustExec(t, f.pool, ctx, "ALTER INDEX public.preflight_items_idx SET (fillfactor=80)")
	err := preflightLifecycle(f, f.engine).WatchApplied(ctx, f.watch, f.id)
	if err == nil {
		t.Fatal("verification reverted an operator-modified index")
	}
	var retained bool
	err = f.pool.QueryRow(ctx, `SELECT outcome='rollback_skipped' AND
        to_regclass('public.preflight_items_idx') IS NOT NULL FROM sage.action_log
        WHERE id=$1`, f.id).Scan(&retained)
	if err != nil || !retained {
		t.Fatalf("retained=%v err=%v", retained, err)
	}
}

func TestFoundationVerifiedRevertProtectsReusedName(t *testing.T) {
	f := preflightNewFixture(t)
	ctx := t.Context()
	mustExec(t, f.pool, ctx, `DROP INDEX public.preflight_items_idx;
        CREATE TABLE public.preflight_items_idx(id int)`)
	t.Cleanup(func() {
		_, err := f.pool.Exec(context.Background(), "DROP TABLE public.preflight_items_idx")
		if err != nil {
			t.Error(err)
		}
	})
	err := preflightLifecycle(f, f.engine).WatchApplied(ctx, f.watch, f.id)
	if err == nil {
		t.Fatal("reused name classified as a completed revert")
	}
	var skipped bool
	err = f.pool.QueryRow(ctx, `SELECT outcome='rollback_skipped' AND
        to_regclass('public.preflight_items_idx') IS NOT NULL FROM sage.action_log
        WHERE id=$1`, f.id).Scan(&skipped)
	if err != nil || !skipped {
		t.Fatalf("skipped=%v err=%v", skipped, err)
	}
}
