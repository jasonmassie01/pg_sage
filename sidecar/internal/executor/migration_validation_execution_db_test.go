package executor

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestMigrationValidationValidatesOnceWithBoundReceipt(t *testing.T) {
	f := newPendingValidation(t)
	if f.digest == "" {
		return
	}
	a := f.propose(t)
	f.assertRows(t, false, true)
	mustExec(t, f.e.pool, f.ctx, "UPDATE public.g7_orders SET v=8 WHERE id=2")
	a = f.approve(t, a)
	f.assertRows(t, false, false)
	got, err := f.e.RunApprovedAction(f.ctx, a, 8)
	if err != nil || got.ActionLogID <= 0 {
		t.Fatalf("run=%+v err=%v", got, err)
	}
	f.assertRows(t, true, false)
	if err := f.e.RollbackAction(f.ctx, got.ActionLogID, "test"); err == nil {
		t.Fatal("a validated NOT NULL must have no automatic inverse")
	}
	if again, err := f.e.RunApprovedAction(f.ctx, a, 8); err == nil || again.ActionLogID != 0 {
		t.Fatalf("replayed approval result=%+v err=%v", again, err)
	}
	var verified bool
	err = f.e.pool.QueryRow(f.ctx, `SELECT q.status='executed' AND q.verification_status='verified'
		AND x.state='recorded' AND x.target_key<>'' AND x.inverse='' AND x.operation=$3
		AND x.pre_state->>'precondition_hash'=$4 AND f.status='resolved'
		AND l.outcome='success' AND l.action_type='validate_not_null' AND l.approved_by=8
		AND l.rollback_sql IS NULL AND l.after_state->'validation'->>'state'='validated'
		AND l.sql_executed=$3 AND d.verdict='execute' AND d.reason='operator_approved'
		AND (SELECT count(*)=1 FROM sage.execution_attempt WHERE finding_id=f.id)
		FROM sage.action_queue q JOIN sage.findings f ON q.finding_id=f.id
		JOIN sage.action_log l ON l.id=q.action_log_id AND l.finding_id=f.id
		JOIN sage.execution_attempt x ON x.action_id=l.id
		JOIN sage.decision d ON d.id=x.decision_id AND d.id=l.decision_id
		WHERE q.id=$1 AND l.id=$2`, a.ID, got.ActionLogID, validationDDL, f.digest).Scan(&verified)
	if err != nil || !verified {
		t.Fatalf("verified receipt=%t err=%v", verified, err)
	}
	f.assertRows(t, true, false)
}

func TestMigrationValidationNeverGuessesMissingData(t *testing.T) {
	f := newPendingValidation(t)
	if f.digest == "" {
		return
	}
	a := f.approve(t, f.propose(t))
	got, err := f.e.RunApprovedAction(f.ctx, a, 8)
	if err == nil || !strings.Contains(err.Error(), "NULL") ||
		!strings.Contains(err.Error(), "owner") || RunUncertainty(err) != "" {
		t.Fatalf("missing owner-correction result=%+v err=%v", got, err)
	}
	f.assertRows(t, false, true)
	var failed bool
	err = f.e.pool.QueryRow(f.ctx, `SELECT q.status='failed' AND x.state='failed'
		AND l.outcome='failed' AND l.rollback_sql IS NULL
		AND l.after_state->'validation'->>'state'='nulls' AND q.reason LIKE '%NULL%'
		AND f.acted_on_at IS NULL AND f.status='open'
		FROM sage.action_queue q JOIN sage.findings f ON f.id=q.finding_id
		JOIN sage.action_log l ON l.id=q.action_log_id
		JOIN sage.execution_attempt x ON x.action_id=l.id WHERE q.id=$1`, a.ID).Scan(&failed)
	if err != nil || !failed {
		t.Fatalf("failure receipt=%t err=%v", failed, err)
	}
}

func TestMigrationValidationBusyTableDoesNotWaitForDDLTimeout(t *testing.T) {
	f := newPendingValidation(t)
	if f.digest == "" {
		return
	}
	mustExec(t, f.e.pool, f.ctx, "UPDATE public.g7_orders SET v=8 WHERE id=2")
	a := f.approve(t, f.propose(t))
	holder, err := f.e.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(f.ctx) }()
	_, err = holder.Exec(f.ctx, "LOCK TABLE public.g7_orders IN SHARE UPDATE EXCLUSIVE MODE")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	result, err := f.e.RunApprovedAction(f.ctx, a, 8)
	if !errors.Is(err, ErrLockNotAvailable) || time.Since(start) > 2*time.Second {
		t.Fatalf("busy result=%+v elapsed=%s err=%v", result, time.Since(start), err)
	}
	f.assertRows(t, false, false)
}

// A database change may commit even when its receipt does not. Recovery must
// keep the ambiguity fence instead of assigning credit or retrying the scan.
func TestMigrationValidationLostReceiptDoesNotBecomeSuccess(t *testing.T) {
	f := newPendingValidation(t)
	if f.digest == "" {
		return
	}
	mustExec(t, f.e.pool, f.ctx, "UPDATE public.g7_orders SET v=8 WHERE id=2")
	a := f.approve(t, f.propose(t))
	mustExec(t, f.e.pool, f.ctx, `ALTER TABLE sage.action_log ADD CONSTRAINT g7_no_record
		CHECK (action_type <> 'validate_not_null')`)
	result, err := f.e.RunApprovedAction(f.ctx, a, 8)
	if !errors.Is(err, ErrExecutedButUnrecorded) || result.ActionLogID != 0 {
		t.Fatalf("lost receipt result=%+v err=%v", result, err)
	}
	f.assertRows(t, true, false)
	mustExec(t, f.e.pool, f.ctx, "ALTER TABLE sage.action_log DROP CONSTRAINT g7_no_record")
	_, err = f.e.pool.Exec(f.ctx, `UPDATE sage.action_queue
		SET heartbeat_at=now()-interval '2 days' WHERE id=$1`, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	fresh := concExecutor(t, f.e.pool, 3000)
	fresh.WithDatabaseName(f.e.databaseName)
	n, err := fresh.RecoverChanges(f.ctx)
	if n != 1 || err != nil {
		t.Fatalf("recovered=%d err=%v", n, err)
	}
	var unresolved bool
	err = f.e.pool.QueryRow(f.ctx, `SELECT q.status='indeterminate' AND q.action_log_id IS NULL
		AND x.state='executed_but_unrecorded' AND x.target_key<>''
		AND NOT EXISTS (SELECT FROM sage.action_log WHERE finding_id=q.finding_id)
		FROM sage.action_queue q JOIN sage.execution_attempt x ON q.finding_id=x.finding_id
		WHERE q.id=$1`, a.ID).Scan(&unresolved)
	if err != nil || !unresolved {
		t.Fatalf("ambiguity fence=%v err=%v", unresolved, err)
	}
	if result, err := fresh.RunApprovedAction(f.ctx, a, 8); err == nil || result.ActionLogID != 0 {
		t.Fatalf("replayed validation=%+v err=%v", result, err)
	}
}

// Exercise the actual before and after hooks in one DDL transaction. Replacing
// the column name after validation must roll back both changes before COMMIT.
func TestMigrationValidationPostcheckRollsBackDrift(t *testing.T) {
	f := newPendingValidation(t)
	if f.digest == "" {
		return
	}
	mustExec(t, f.e.pool, f.ctx, "UPDATE public.g7_orders SET v=8 WHERE id=2")
	a := f.approve(t, f.propose(t))
	ctx := context.WithValue(f.ctx, approvedProposalKey{}, a)
	d := ActionPolicyDecision{LockCeilingMS: 650}
	run, err := f.e.validationScan(a, d)
	if err != nil {
		t.Fatal(err)
	}
	var observed bool
	inject := func(o *ddlOpts) {
		after := o.after
		o.after = func(ctx context.Context, tx pgx.Tx) error {
			err := tx.QueryRow(ctx, `SELECT convalidated AND
				current_setting('transaction_timeout')::interval > interval '0' AND
				current_setting('transaction_timeout')::interval <= interval '650 ms' AND
				EXISTS (SELECT FROM pg_locks WHERE pid=pg_backend_pid() AND granted
					AND mode='ShareUpdateExclusiveLock' AND relation=c.conrelid)
				FROM pg_constraint c WHERE conrelid='public.g7_orders'::regclass AND conname='nn'`).
				Scan(&observed)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "ALTER TABLE public.g7_orders RENAME v TO moved"); err != nil {
				return err
			}
			return after(ctx, tx)
		}
	}
	err = ExecInTransaction(ctx, f.e.pool, validationDDL, run.limit, run.guard, inject)
	if !observed || !errors.Is(err, ErrValidationChanged) {
		t.Fatalf("observed validation under lock=%t error=%v", observed, err)
	}
	f.assertRows(t, false, false)
}
