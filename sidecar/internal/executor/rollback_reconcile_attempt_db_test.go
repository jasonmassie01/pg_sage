package executor

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// exec-attempts-03: a rollback interrupted while its recovery attempt was
// open stayed rolling_back for ever: the reconciler refused on the open
// attempt every cycle and discarded what its probe found. Past the grace
// no rollback DDL can still run, so a catalog probe that positively shows
// the index rollback not in effect settles the attempt as failed and the
// action as rollback_failed, which an operator can retry.

// openRecoveryAttempt records the recovery attempt an interrupted rollback
// of action id left open, in state.
func openRecoveryAttempt(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id int64,
	operation, state string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `INSERT INTO sage.execution_attempt
		(database_name, effect_kind, source_action_id, content_hash, idempotency_key,
		 operation, inverse, pre_state, state)
		VALUES (current_database(), 'recovery', $1::bigint, 'h', 'recovery:' || $1::bigint,
		        $2, '', '{}'::jsonb, $3)`, id, operation, state); err != nil {
		t.Fatalf("open recovery attempt: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(),
			"DELETE FROM sage.execution_attempt WHERE source_action_id=$1", id)
	})
}

func recoveryAttemptState(t *testing.T, ctx context.Context, pool *pgxpool.Pool,
	id int64) (string, int64) {
	t.Helper()
	var state string
	var action int64
	if err := pool.QueryRow(ctx, `SELECT state, COALESCE(action_id, 0)
		FROM sage.execution_attempt WHERE source_action_id=$1 AND effect_kind='recovery'
		ORDER BY id LIMIT 1`, id).Scan(&state, &action); err != nil {
		t.Fatalf("read recovery attempt: %v", err)
	}
	return state, action
}

func TestReconcileStuck_OpenRecoveryNotInEffectSettlesAndRetries(t *testing.T) {
	pool, ctx := requireDB(t)
	exec := stuckExecutor(t, pool)
	_, index := stuckIndex(t, ctx, pool)
	drop := "DROP INDEX CONCURRENTLY IF EXISTS " + index
	id := insertStuckRollback(t, ctx, pool, "create_index", drop, stuckGrace(exec)+time.Minute)
	openRecoveryAttempt(t, ctx, pool, id, drop, "indeterminate")

	if n := reconcileOnce(t, ctx, exec); n < 1 {
		t.Fatalf("settled %d rows, want the stuck one", n)
	}
	if outcome, _ := actionOutcomeFor(t, pool, id); outcome != "rollback_failed" {
		t.Fatalf("outcome = %q, want rollback_failed (the index is still there)", outcome)
	}
	r := actionReason(t, ctx, pool, id)
	if !strings.Contains(r, "still exists") || !strings.Contains(r, "can be retried") {
		t.Fatalf("reason = %q, want the probe detail and the retry", r)
	}
	if state, action := recoveryAttemptState(t, ctx, pool, id); state != "failed" ||
		action != id {
		t.Fatalf("recovery attempt = %s/%d, want failed on action %d", state, action, id)
	}
	if err := exec.RollbackAction(ctx, id, "operator retry"); err != nil {
		t.Fatalf("retry rollback: %v", err)
	}
	if outcome, _ := actionOutcomeFor(t, pool, id); outcome != "rolled_back" {
		t.Fatalf("outcome after retry = %q, want rolled_back", outcome)
	}
}

// An executed_but_unrecorded recovery may have run: the reconciler keeps
// refusing, but records what its probe found on the action.
func TestReconcileStuck_UnrecordedRecoveryRefusesWithTheProbeDetail(t *testing.T) {
	pool, ctx := requireDB(t)
	exec := stuckExecutor(t, pool)
	_, index := stuckIndex(t, ctx, pool)
	drop := "DROP INDEX CONCURRENTLY IF EXISTS " + index
	id := insertStuckRollback(t, ctx, pool, "create_index", drop, stuckGrace(exec)+time.Minute)
	openRecoveryAttempt(t, ctx, pool, id, drop, "executed_but_unrecorded")

	_, err := exec.reconcileStuckRollback(ctx, id)
	if !errors.Is(err, ErrIndeterminate) || !strings.Contains(err.Error(), "still exists") {
		t.Fatalf("reconcile = %v, want indeterminate with the probe detail", err)
	}
	if outcome, _ := actionOutcomeFor(t, pool, id); outcome != "rolling_back" {
		t.Fatalf("outcome = %q, want rolling_back", outcome)
	}
	if r := actionReason(t, ctx, pool, id); !strings.Contains(r, "still exists") {
		t.Fatalf("reason = %q, want the probe detail recorded", r)
	}
	if state, _ := recoveryAttemptState(t, ctx, pool, id); state != "executed_but_unrecorded" {
		t.Fatalf("recovery attempt = %s, want it left for an operator", state)
	}
}

// With no rollback SQL nothing was probed, so an open recovery attempt
// is not proven not to have run: it stays open for an operator, and the
// action stays rolling_back, instead of being settled as failed.
func TestReconcileStuck_NoRollbackSQLLeavesTheOpenRecovery(t *testing.T) {
	pool, ctx := requireDB(t)
	exec := stuckExecutor(t, pool)
	id := insertStuckRollback(t, ctx, pool, "create_index", "", stuckGrace(exec)+time.Minute)
	openRecoveryAttempt(t, ctx, pool, id, "DROP INDEX CONCURRENTLY IF EXISTS x",
		"indeterminate")

	if _, err := exec.reconcileStuckRollback(ctx, id); !errors.Is(err, ErrIndeterminate) {
		t.Fatalf("reconcile = %v, want indeterminate", err)
	}
	if outcome, _ := actionOutcomeFor(t, pool, id); outcome != "rolling_back" {
		t.Fatalf("outcome = %q, want rolling_back", outcome)
	}
	if state, _ := recoveryAttemptState(t, ctx, pool, id); state != "indeterminate" {
		t.Fatalf("recovery attempt = %s, want it left indeterminate", state)
	}
}

// manualAttemptSettle seeds a historical state for this isolated fixture only.
// Operators must follow the evidence and escalation process in docs/deep-review.md.
const manualAttemptSettle = `UPDATE sage.execution_attempt
   SET state = $2, action_id = COALESCE(source_action_id, $3), settled_at = clock_timestamp()
 WHERE id = $1 AND state IN ('indeterminate', 'executed_but_unrecorded')`

// After a recovery is independently confirmed ineffective and its attempt
// recorded as failed, reconciliation settles the action and permits a retry.
func TestReconcileStuck_ManualSettleOfAnUnrecordedRecoveryUnblocks(t *testing.T) {
	pool, ctx := requireDB(t)
	exec := stuckExecutor(t, pool)
	_, index := stuckIndex(t, ctx, pool)
	drop := "DROP INDEX CONCURRENTLY IF EXISTS " + index
	id := insertStuckRollback(t, ctx, pool, "create_index", drop, stuckGrace(exec)+time.Minute)
	openRecoveryAttempt(t, ctx, pool, id, drop, "executed_but_unrecorded")
	if _, err := exec.reconcileStuckRollback(ctx, id); !errors.Is(err, ErrIndeterminate) {
		t.Fatalf("reconcile before the hand settle = %v, want indeterminate", err)
	}
	var attempt int64
	if err := pool.QueryRow(ctx, `SELECT id FROM sage.execution_attempt
		WHERE source_action_id=$1 AND effect_kind='recovery'`, id).Scan(&attempt); err != nil {
		t.Fatalf("find the attempt: %v", err)
	}
	tag, err := pool.Exec(ctx, manualAttemptSettle, attempt, "failed", nil)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("hand settle: %v (%d rows)", err, tag.RowsAffected())
	}
	if state, action := recoveryAttemptState(t, ctx, pool, id); state != "failed" ||
		action != id {
		t.Fatalf("recovery attempt = %s/%d, want failed on action %d", state, action, id)
	}
	if changed, err := exec.reconcileStuckRollback(ctx, id); err != nil || !changed {
		t.Fatalf("reconcile after the hand settle = %v, %v; want settled", changed, err)
	}
	if outcome, _ := actionOutcomeFor(t, pool, id); outcome != "rollback_failed" {
		t.Fatalf("outcome = %q, want rollback_failed (the index is still there)", outcome)
	}
	if err := exec.RollbackAction(ctx, id, "operator retry"); err != nil {
		t.Fatalf("retry rollback: %v", err)
	}
	if outcome, _ := actionOutcomeFor(t, pool, id); outcome != "rolled_back" {
		t.Fatalf("outcome after retry = %q, want rolled_back", outcome)
	}
}
