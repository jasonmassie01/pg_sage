package executor

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Observe the real DDL backend from the control pool. Disable the executor
// once PostgreSQL finishes the statement but before the transaction commits.
type validationTrace struct {
	e                 *Executor
	witness, executed bool
	err               error
}

type observedValidation struct{}

func (v *validationTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn,
	start pgx.TraceQueryStartData) context.Context {
	if start.SQL != validationDDL {
		return ctx
	}
	v.err = v.e.controlDB().QueryRow(ctx, `SELECT EXISTS (
		SELECT FROM pg_catalog.pg_locks WHERE pid=$1 AND locktype='advisory' AND granted
		AND database=(SELECT oid FROM pg_database WHERE datname=current_database()))
		AND (SELECT count(DISTINCT relation)=3 FROM pg_catalog.pg_locks
			WHERE pid=$1 AND granted AND locktype='relation'
			AND mode IN ('RowShareLock','RowExclusiveLock')
			AND relation IN ('sage.execution_attempt'::regclass,
				'sage.action_queue'::regclass,'sage.findings'::regclass))`,
		int32(conn.PgConn().PID())).Scan(&v.witness)
	return context.WithValue(ctx, observedValidation{}, true)
}

func (v *validationTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn,
	end pgx.TraceQueryEndData) {
	if ctx.Value(observedValidation{}) == true && end.Err == nil {
		v.executed = true
		v.e.SetExecutorEnabled(false)
	}
}

func TestMigrationValidationRechecksAfterScanOnWitnessedBackend(t *testing.T) {
	f := newPendingValidation(t)
	if f.digest == "" {
		return
	}
	mustExec(t, f.e.pool, f.ctx, "UPDATE public.g7_orders SET v=8 WHERE id=2")
	a := f.approve(t, f.propose(t))
	trace := &validationTrace{e: f.e}
	cfg := f.e.pool.Config()
	cfg.ConnConfig.Tracer = trace
	actor, err := pgxpool.NewWithConfig(f.ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer actor.Close()
	f.e.WithActionPool(actor)
	result, err := f.e.RunApprovedAction(f.ctx, a, 8)
	var noCommit bool
	read := f.e.pool.QueryRow(f.ctx, `SELECT NOT (pre_state ? 'validation_commit')
		FROM sage.execution_attempt WHERE finding_id=$1`, a.FindingID).Scan(&noCommit)
	f.assertRows(t, false, false)
	if !trace.witness || !trace.executed || trace.err != nil || err == nil ||
		result.VerificationStatus == "verified" || !noCommit || read != nil {
		t.Fatalf("witness=%t scan=%t seen=%v err=%v result=%+v rollback=%t read=%v",
			trace.witness, trace.executed, trace.err, err, result, noCommit, read)
	}
}

func TestMigrationValidationPreservesTighterServerLimits(t *testing.T) {
	f := newPendingValidation(t)
	if f.digest == "" {
		return
	}
	mustExec(t, f.e.pool, f.ctx, "UPDATE public.g7_orders SET v=8 WHERE id=2")
	a := f.approve(t, f.propose(t))
	cfg := f.e.pool.Config()
	cfg.ConnConfig.RuntimeParams["statement_timeout"] = "500ms"
	cfg.ConnConfig.RuntimeParams["lock_timeout"] = "375ms"
	actor, err := pgxpool.NewWithConfig(f.ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer actor.Close()
	run, err := f.e.validationScan(a, ActionPolicyDecision{})
	if err != nil {
		t.Fatal(err)
	}
	stop := errors.New("stop the observation before commit")
	var bounded bool
	observe := func(o *ddlOpts) {
		o.after = func(ctx context.Context, tx pgx.Tx) error {
			err := tx.QueryRow(ctx, `SELECT
				current_setting('statement_timeout')::interval <= interval '500ms'
				AND current_setting('lock_timeout')::interval <= interval '375ms'
				AND current_setting('statement_timeout')::interval > interval '0'
				AND current_setting('lock_timeout')::interval > interval '0'`).Scan(&bounded)
			return errors.Join(err, stop)
		}
	}
	err = ExecInTransaction(f.ctx, actor, validationDDL, run.limit,
		WithLockTimeout(1200), run.guard, observe)
	f.assertRows(t, false, false)
	if !bounded || !errors.Is(err, stop) {
		t.Fatalf("server limits retained=%t err=%v", bounded, err)
	}
}
