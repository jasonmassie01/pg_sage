package executor

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/recommendation"
	"github.com/pg-sage/sidecar/internal/store"
)

// AT-EXEC-1. Each accepted spelling must take exactly the same inverse guard.
func TestFoundationCreateBinding(t *testing.T) {
	for _, prefix := range []string{"CREATE UNIQUE INDEX ", "CREATE\nINDEX\t",
		"create unique\nindex concurrently ", "create index concurrently "} {
		sql := prefix + `"Ix" ON public.orders (id)`
		for _, bad := range []string{"DROP INDEX public.ix", "DROP INDEX public.other",
			`DROP INDEX elsewhere."Ix"`, `DROP INDEX public."Ix" CASCADE`} {
			if !errors.Is(checkIndexRollback(sql, bad), ErrRollbackMismatch) {
				t.Errorf("accepted %s -> %s", sql, bad)
			}
		}
		if err := checkIndexRollback(sql, `DROP INDEX public."Ix"`); err != nil ||
			categorizeAction(sql) != "create_index" {
			t.Errorf("valid create %s: %v, kind %s", sql, err, categorizeAction(sql))
		}
	}
	err := checkIndexRollback("CREATE INDEX ON public.t (a)", "DROP INDEX public.t_a")
	if !errors.Is(err, ErrRollbackMismatch) {
		t.Errorf("assigned guessed inverse to unnamed index: %v", err)
	}
}

// AT-EXEC-5. No scheduling or concurrency applies to this pure comparator.
func TestFoundationDefinitionPreservesSemantics(t *testing.T) {
	const sql = `CREATE INDEX "Ix" ON public.t ("Key") WHERE v = 'ACTIVE  CONCURRENTLY'`
	for _, bad := range []string{strings.Replace(sql, "ACTIVE", "active", 1),
		strings.Replace(sql, "  ", " ", 1), strings.Replace(sql, "Key", "key", 1),
		strings.Replace(sql, "Ix", "ix", 1), strings.Replace(sql, "CONCURRENTLY", "", 1),
		"", "bad", sql + "; SELECT 1"} {
		if sameIndexDefinition(sql, bad) {
			t.Errorf("false equivalence: %q", bad)
		}
	}
	if !sameIndexDefinition(sql, strings.Replace(sql, "INDEX ", "INDEX CONCURRENTLY ", 1)) {
		t.Error("execution modifier changed index semantics")
	}
}

func TestFoundationDefinitionCatalog(t *testing.T) {
	pool := concDB(t)
	ctx := context.Background()
	mustExec(t, pool, ctx, "CREATE TABLE public.t(v text)")
	mustExec(t, pool, ctx, "CREATE INDEX ix ON public.t(v) WHERE v = 'ACTIVE'")
	ddl, err := pinnedIndexDefinition(ctx, pool, "public.ix")
	if err != nil || !strings.Contains(ddl, "ACTIVE") {
		t.Fatalf("definition: %q, %v", ddl, err)
	}
	changed := strings.Replace(ddl, "ACTIVE", "active", 1)
	state, _, err := rollbackIndexTarget(ctx, pool, changed)
	if err != nil || state != rollbackTargetDifferent {
		t.Fatalf("different partial index reported as %d, %v", state, err)
	}
}

func TestFoundationManualIndexOwnership(t *testing.T) {
	ctx := context.Background()
	pool := concDB(t)
	e := concExecutor(t, pool, 5000)
	mustExec(t, pool, ctx, "CREATE TABLE public.t(id int, v text)")
	mustExec(t, pool, ctx, "CREATE INDEX other ON public.t(v)")
	const sql = "CREATE UNIQUE\nINDEX CONCURRENTLY ix ON public.t(id)"
	fid := concFinding(t, pool, "t", sql)
	id, err := e.ExecuteManual(ctx, fid, sql, "DROP INDEX public.other", nil)
	if id != 0 || !errors.Is(err, ErrRollbackMismatch) {
		t.Fatalf("wrong inverse accepted: %d, %v", id, err)
	}
	id, err = e.ExecuteManual(ctx, fid, sql, "DROP INDEX CONCURRENTLY public.ix", nil)
	if id <= 0 || err != nil {
		t.Fatalf("valid forward: %d, %v", id, err)
	}
	mustExec(t, pool, ctx, "DROP INDEX public.ix; CREATE UNIQUE INDEX ix ON public.t(id)")
	if err := e.RollbackAction(ctx, id, "test"); err == nil {
		t.Fatal("rollback executed against a replacement")
	}
	for _, name := range []string{"ix", "other"} {
		if _, valid := concIndex(t, pool, name); !valid {
			t.Errorf("lost index %s", name)
		}
	}
}

func TestFoundationNoOpDoesNotOwnIndex(t *testing.T) {
	ctx := context.Background()
	pool := concDB(t)
	e := concExecutor(t, pool, 5000)
	mustExec(t, pool, ctx, "CREATE TABLE public.t(id int); CREATE INDEX ix ON public.t(id)")
	const sql = "CREATE INDEX CONCURRENTLY IF NOT EXISTS ix ON public.t(id)"
	fid := concFinding(t, pool, "t", sql)
	id, err := e.ExecuteManual(ctx, fid, sql, "DROP INDEX CONCURRENTLY public.ix", nil)
	if err == nil {
		if id < 1 || oneAction(t, pool, fid).rollbackSQL != "" {
			t.Fatalf("no-op acquired rollback authority: %d", id)
		}
		if err := e.RollbackAction(ctx, id, "test"); err == nil {
			t.Fatal("no-op reversed an index owned by another user")
		}
	} else if !errors.Is(err, ErrRollbackMismatch) {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, valid := concIndex(t, pool, "ix"); !valid {
		t.Fatal("lost original index")
	}
}

// AT-EXEC-2. The production queue must approve a restore with a resolved finding.
func TestFoundationWithheldRestoreApproval(t *testing.T) {
	f := newRestoreFixture(t, false)
	if err := SetEmergencyStop(f.ctx, f.pool, true, "test"); err != nil {
		t.Fatal(err)
	}
	f.monitor()
	card := f.restoreCard(t)
	if err := SetEmergencyStop(f.ctx, f.pool, false, "test"); err != nil {
		t.Fatal(err)
	}
	if !findingActed(t, f.pool, card.FindingID) {
		t.Fatal("forward finding still open")
	}
	queue := store.NewActionStore(f.pool)
	mustExec(t, f.pool, f.ctx, "UPDATE sage.action_queue SET proposed_sql='changed'")
	if _, err := queue.Approve(f.ctx, card.ID, 1); err == nil {
		t.Fatal("changed SQL approved")
	}
	if _, err := f.pool.Exec(f.ctx, "UPDATE sage.action_queue SET proposed_sql=$1 WHERE id=$2",
		card.ProposedSQL, card.ID); err != nil {
		t.Fatal(err)
	}
	approved, err := queue.Approve(f.ctx, card.ID, 1)
	if err != nil || approved.Status != "approved" || *approved.DecidedBy != 1 {
		t.Fatalf("approval: %+v, %v", approved, err)
	}
	if _, err := queue.Approve(f.ctx, card.ID, 1); err == nil {
		t.Fatal("approved twice")
	}
	run, err := f.e.RunApprovedAction(f.ctx, *approved, 1)
	if err != nil || run.ActionLogID != f.action || indexDef(t, f.ctx, f.pool, f.index) == "" {
		t.Fatalf("restore: %+v, %v", run, err)
	}
}

// AT-EXEC-3. An unavailable ledger cannot return success or permit another attempt.
func TestFoundationPostEffectFailure(t *testing.T) {
	ctx := context.Background()
	pool := concDB(t)
	e := concExecutor(t, pool, 5000)
	mustExec(t, pool, ctx, "CREATE TABLE public.t(id int)")
	const sql = "CREATE INDEX CONCURRENTLY ix ON public.t(id)"
	fid := concFinding(t, pool, "t", sql)
	mustExec(t, pool, ctx, `CREATE FUNCTION public.stop_ledger() RETURNS trigger AS $$
        BEGIN RAISE EXCEPTION 'injected ledger failure'; END $$ LANGUAGE plpgsql;
        CREATE TRIGGER stop_ledger BEFORE INSERT ON sage.action_log
        FOR EACH ROW EXECUTE FUNCTION public.stop_ledger()`)
	id, err := e.ExecuteManual(ctx, fid, sql, "", nil)
	if _, valid := concIndex(t, pool, "ix"); !valid {
		t.Fatal("effect missing")
	}
	if id != 0 || !errors.Is(err, ErrExecutedButUnrecorded) || actionLogCount(t, pool) != 0 {
		t.Fatalf("action=%d err=%v", id, err)
	}
	var state, operation string
	var settled bool
	err = pool.QueryRow(ctx, `SELECT state, operation, action_id IS NOT NULL
        FROM sage.execution_attempt WHERE finding_id=$1`, fid).Scan(&state, &operation, &settled)
	if err != nil || state != "executed_but_unrecorded" || operation != sql || settled {
		t.Fatalf("receipt=%s %q settled=%v err=%v", state, operation, settled, err)
	}
	mustExec(t, pool, ctx, "DROP TRIGGER stop_ledger ON sage.action_log")
	restarted := concExecutor(t, pool, 5000)
	_, err = restarted.ExecuteManual(ctx, fid, sql, "", nil)
	if !errors.Is(err, ErrIndeterminate) || actionLogCount(t, pool) != 0 {
		t.Fatalf("retry after restart: %v", err)
	}
}

func TestFoundationAttemptFence(t *testing.T) {
	fx := newRecFixture(t, autovacuumProbe2, policy.VerdictExecute)
	rec := fx.propose(t)
	claim, err := fx.recs.Claim(fx.ctx, recommendation.ClaimRequest{ID: rec.ID,
		Revision: rec.Revision, ApproveAs: "user:1", Lease: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := fx.exec.beginAttempt(fx.ctx, fx.id, fx.sql, "", map[string]any{},
				0, &claim)
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	started, blocked := 0, 0
	for err := range results {
		if err == nil {
			started++
		} else if errors.Is(err, ErrIndeterminate) {
			blocked++
		}
	}
	if started != 1 || blocked != 1 {
		t.Fatalf("started=%d blocked=%d", started, blocked)
	}
	_, err = fx.pool.Exec(fx.ctx, `UPDATE sage.recommendation SET
        lease_until=now()-interval '1 hour' WHERE id=$1`, rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	n, err := fx.recs.RecoverStaleApplying(fx.ctx, fx.exec.databaseName)
	if n != 0 || err != nil || fx.get(t, rec.ID).State != recommendation.StateApplying {
		t.Fatalf("interrupted claim was recycled: %d, %v", n, err)
	}
}

// AT-EXEC-4. Approval may never select caller-supplied text around an active claim.
func TestFoundationImmutableOperation(t *testing.T) {
	fx := newRecFixture(t, autovacuumProbe2, policy.VerdictExecute)
	rec := fx.propose(t)
	_, err := fx.recs.Claim(fx.ctx, recommendation.ClaimRequest{ID: rec.ID,
		Revision: rec.Revision, ApproveAs: "user:1", Lease: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{strings.ToLower(fx.sql), strings.Replace(fx.sql, " ", "\n", 1)} {
		id, err := fx.exec.ExecuteManual(fx.ctx, int(fx.id), sql, "", nil)
		if id != 0 || (!errors.Is(err, ErrFindingSQLMismatch) &&
			!errors.Is(err, recommendation.ErrConflict)) || fx.probeApplied(t) {
			t.Fatalf("spelling escaped claim: action=%d err=%v", id, err)
		}
	}
}

func TestFoundationConfigRecoveryDrift(t *testing.T) {
	pool := concDB(t)
	ctx := context.Background()
	e := concExecutor(t, pool, 5000)
	mustExec(t, pool, ctx, "CREATE TABLE public.t(id int)")
	const sql = "ALTER TABLE public.t ALTER COLUMN id SET STATISTICS 500"
	fid := concFinding(t, pool, "t", sql)
	id, err := e.ExecuteManual(ctx, fid, sql, "", nil)
	if err != nil || id <= 0 {
		t.Fatalf("statistics target: %d %v", id, err)
	}
	mustExec(t, pool, ctx, "ALTER TABLE public.t ALTER COLUMN id SET STATISTICS 220")
	if err := e.RollbackAction(ctx, id, "test"); err == nil {
		t.Fatal("revert overwrote changed target")
	}
	if v := statTarget(t, ctx, pool, "public.t", "id"); v == nil || *v != 220 {
		t.Fatalf("intervening value lost, got %v", v)
	}
}

// No concurrent behavior. Classify a single command's completion signal.
func TestFoundationAmbiguousCompletion(t *testing.T) {
	for _, err := range []error{io.EOF, io.ErrUnexpectedEOF, context.Canceled,
		context.DeadlineExceeded, &pgconn.PgError{Code: "08006"},
		&pgconn.PgError{Code: "40003"}, &pgconn.PgError{Severity: "FATAL"}} {
		if !ambiguousExecution(err) {
			t.Errorf("lost response %v became retryable", err)
		}
	}
	for _, err := range []error{nil, &pgconn.PgError{Code: "23505"}, errors.New("invalid SQL")} {
		if ambiguousExecution(err) {
			t.Errorf("known outcome %v became indeterminate", err)
		}
	}
}

// Stop only our own test's CREATE INDEX session. The open insert holds
// the nontransactional build between catalog registration and validation.
func TestFoundationInterruptedConcurrentBuild(t *testing.T) {
	pool := concDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	e := concExecutor(t, pool, 30000)
	mustExec(t, pool, ctx, "CREATE TABLE public.t(id int)")
	const sql = "CREATE INDEX CONCURRENTLY ix ON public.t(id)"
	fid := concFinding(t, pool, "t", sql)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, "INSERT INTO public.t VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := e.ExecuteManual(ctx, fid, sql, "", nil); done <- err }()
	var killed bool
	for !killed {
		err := pool.QueryRow(ctx, `SELECT COALESCE(bool_or(pg_terminate_backend(p.pid)),false)
            FROM pg_stat_progress_create_index p
            WHERE p.datname=current_database() AND p.relid='public.t'::regclass
              AND p.command='CREATE INDEX CONCURRENTLY' AND EXISTS (
                  SELECT 1 FROM sage.execution_attempt
                  WHERE finding_id=$1 AND state='indeterminate')`, fid).Scan(&killed)
		if err != nil {
			t.Fatal(err)
		}
		if !killed {
			select {
			case err := <-done:
				t.Fatalf("build ended before interruption: %v", err)
			case <-time.After(25 * time.Millisecond):
			}
		}
	}
	// Once interrupted, release the fixture writer so the remnant cleanup
	// is not itself delayed until lock_timeout.
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrIndeterminate) || actionLogCount(t, pool) != 0 {
		t.Fatalf("interrupted build became a settled action: %v", err)
	}
	if err := e.checkAttempt(ctx, fid); !errors.Is(err, ErrIndeterminate) {
		t.Fatalf("interrupted build can retry: %v", err)
	}
}
