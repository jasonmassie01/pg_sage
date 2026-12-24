package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// retentionRun carries one retention batch from admission to verification.
type retentionRun struct {
	executor *Executor
	request  RetentionRequest
	outcome  RetentionOutcome
	attempt  int64
}

// admit refuses a request the pipeline cannot run or verify, before any
// lease, slot or action record.
func (r *retentionRun) admit(context.Context, int64) error {
	switch {
	case r.executor.pool == nil:
		return errors.New("retention delete: database pool unavailable")
	case r.request.Delete == nil:
		return errors.New("retention delete: no batch to run")
	case strings.TrimSpace(r.request.Target) == "":
		return errors.New("retention delete: no target table")
	case r.request.BatchLimit <= 0:
		return errors.New("retention delete: batch limit must be positive")
	case r.request.Bound <= 0:
		return errors.New("retention delete: the reviewed dry run authorizes no more rows")
	}
	return nil
}

// maxRows is the most the batch may delete: its own limit and what the
// reviewed dry run still authorizes.
func (r *retentionRun) maxRows() int64 {
	return min(int64(r.request.BatchLimit), r.request.Bound)
}

// statement describes the batch for the action log and the lease. It is
// never executed: the batch's own SQL binds the cutoff as a parameter.
func (r *retentionRun) statement() string {
	return fmt.Sprintf("DELETE FROM %s WHERE %s < '%s' (retention batch of at most %d rows)",
		r.request.Target, r.request.Column, r.request.Cutoff.UTC().Format(time.RFC3339),
		r.maxRows())
}

// execute records the action before anything is deleted, then runs the
// batch under the decision's lock timeout. A batch that refuses (identity
// changed, lock timeout, in-transaction verification) rolls back and the
// action is recorded as failed.
func (r *retentionRun) execute(ctx context.Context, decision ActionPolicyDecision) (int64, error) {
	e := r.executor
	if err := r.refuseOpenAttempt(ctx); err != nil {
		return 0, err
	}
	actionID, err := r.recordStart(ctx, decision.DecisionID)
	if err != nil {
		return 0, err
	}
	r.attempt, err = e.beginEffect(ctx, specialistEffect{kind: "retention", source: actionID,
		operation: r.statement(), decision: decision.DecisionID, before: r.beforeState(),
		key: r.attemptKey()})
	if err != nil {
		recordErr := recordActionOutcome(ctx, e.pool, e.logFn, actionID,
			"failed", "batch not started: "+err.Error())
		return 0, errors.Join(err, recordErr)
	}
	outcome, err := r.request.Delete(ctx, RetentionExecution{
		ActionID:      actionID,
		LockTimeoutMS: e.lockTimeoutMS(r.statement(), decision),
		MaxRows:       r.maxRows(),
	})
	if ambiguousExecution(err) || needsReconciliation(err) {
		return actionID, fmt.Errorf("%w: inspect retention attempt %d: %w",
			ErrIndeterminate, r.attempt, err)
	}
	if err != nil {
		if failed := r.settle(ctx, actionID, err); failed != nil {
			return actionID, errors.Join(err, failed)
		}
		_ = recordActionOutcome(ctx, e.pool, e.logFn, actionID, "failed",
			"retention batch rolled back: "+err.Error())
		return actionID, fmt.Errorf("retention batch: %w", err)
	}
	r.outcome = outcome
	return actionID, nil
}

// attemptKey is the batch's durable fence: one unresolved batch per column.
func (r *retentionRun) attemptKey() string {
	return fmt.Sprintf("retention:%s:%s", r.request.Target, r.request.Column)
}

// refuseOpenAttempt refuses a batch while an earlier one is unresolved,
// before anything is recorded, so a retry each cycle does not append a
// failed action; beginEffect's unique key still fences a race.
func (r *retentionRun) refuseOpenAttempt(ctx context.Context) error {
	e := r.executor
	var open int64
	err := e.pool.QueryRow(ctx, `/* pg_sage executor */ SELECT COALESCE(max(id), 0)
  FROM sage.execution_attempt
  WHERE database_name=COALESCE(NULLIF($1,''),current_database()) AND idempotency_key=$2
   AND state IN ('indeterminate','executed_but_unrecorded')`,
		e.databaseName, r.attemptKey()).Scan(&open)
	if err != nil {
		return fmt.Errorf("check unresolved retention batch (nothing deleted): %w", err)
	}
	if open > 0 {
		return fmt.Errorf("%w: reconcile retention attempt %d before retry", ErrIndeterminate,
			open)
	}
	return nil
}

func (r *retentionRun) beforeState() map[string]any {
	return map[string]any{
		"target": r.request.Target, "retention_column": r.request.Column,
		"cutoff": r.request.Cutoff.UTC(), "candidate_rows": r.request.Candidates,
		"reviewed_bound": r.request.Bound, "max_rows": r.maxRows(),
		"dry_run_id": r.request.DryRunID, "predicted_effect": r.prediction(),
	}
}

func (r *retentionRun) recordStart(ctx context.Context, decisionID int64) (int64, error) {
	e := r.executor
	before, err := json.Marshal(r.beforeState())
	if err != nil {
		return 0, fmt.Errorf("encode retention action: %w", err)
	}
	var actionID int64
	err = e.pool.QueryRow(ctx, `/* pg_sage executor */ INSERT INTO sage.action_log
		(action_type, sql_executed, before_state, outcome, decision_id, database_id)
		VALUES ('retention_delete', $1, $2, 'pending', NULLIF($3, 0), $4::bigint)
		RETURNING id`, r.statement(), before, decisionID, e.databaseIDValue()).
		Scan(&actionID)
	if err != nil {
		return 0, fmt.Errorf("record retention action (nothing deleted): %w", err)
	}
	e.recordPrediction(ctx, actionID, map[string]any{"predicted_effect": r.prediction()})
	return actionID, nil
}

// errRetentionUnreadable: the batch's durable record could not be read
// back. The committed batch stays recorded; its verification is
// unverifiable, not a violation.
var errRetentionUnreadable = errors.New("retention run could not be read back")

// verify checks the committed batch against what it was authorized for
// and records the verdict. The batch verified its rows before commit; this
// independently re-checks its report and its durable record. The batch
// committed whatever this finds, so its attempt is always recorded; only
// a violation fails the action.
func (r *retentionRun) verify(ctx context.Context, actionID int64) error {
	e := r.executor
	err := r.verifyOutcome(ctx, actionID)
	if err == nil {
		return r.recordSuccess(ctx, actionID)
	}
	outcome := "failed"
	if errors.Is(err, errRetentionUnreadable) {
		outcome = "success"
	}
	if settleErr := r.settleCommitted(ctx, actionID, outcome, err.Error()); settleErr != nil {
		return errors.Join(err, settleErr)
	}
	if _, finalizeErr := finalizeActionVerification(ctx, e.pool, actionID,
		"unverifiable", err.Error()); finalizeErr != nil {
		e.logFn("executor", "record retention verification for action %d: %v",
			actionID, finalizeErr)
	}
	r.recordOutcome(ctx, actionID, r.failedVerdict(err))
	if outcome == "success" {
		e.logFn("executor", "retention action %d committed; verification unverifiable: %v",
			actionID, err)
		return nil
	}
	return err
}

func (r *retentionRun) verifyOutcome(ctx context.Context, actionID int64) error {
	o := r.outcome
	if o.OutsidePredicate != 0 || o.OutsideRelation != 0 {
		return fmt.Errorf("%w: %d deleted rows outside the declared predicate, %d outside "+
			"the contracted relation", ErrRetentionUnverified, o.OutsidePredicate,
			o.OutsideRelation)
	}
	if o.Deleted < 0 || o.Deleted > r.maxRows() {
		return fmt.Errorf("%w: deleted %d rows, the reviewed bound allowed %d",
			ErrRetentionUnverified, o.Deleted, r.maxRows())
	}
	var disposition string
	var recorded, recordedAction int64
	err := r.executor.pool.QueryRow(ctx, `/* pg_sage executor */ SELECT disposition, deleted_rows,
		COALESCE(action_id, 0) FROM sage.retention_run WHERE id=$1`, o.RunID).
		Scan(&disposition, &recorded, &recordedAction)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: retention run %d is not recorded", ErrRetentionUnverified,
			o.RunID)
	}
	if err != nil {
		return fmt.Errorf("%w: read retention run %d: %w", errRetentionUnreadable, o.RunID, err)
	}
	if disposition != "applied" || recorded != o.Deleted || recordedAction != actionID {
		return fmt.Errorf("%w: retention run %d records %s of %d rows for action %d; the "+
			"batch reported %d rows for action %d", ErrRetentionUnverified, o.RunID,
			disposition, recorded, recordedAction, o.Deleted, actionID)
	}
	return nil
}

// settle records a batch that rolled back: its attempt failed, nothing
// deleted. The caller records the action's failure.
func (r *retentionRun) settle(ctx context.Context, id int64, failed error) error {
	clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	err := pgx.BeginTxFunc(clean, r.executor.pool, readCommitted, func(tx pgx.Tx) error {
		return settleAttempt(clean, tx, r.attempt, id, failed)
	})
	if err != nil {
		return fmt.Errorf("%w: failed retention attempt %d: %w",
			ErrIndeterminate, r.attempt, err)
	}
	return nil
}

// settleCommitted records a committed batch: the action's outcome, the
// rows it deleted and its run, and its attempt as recorded, atomically.
func (r *retentionRun) settleCommitted(ctx context.Context, id int64,
	outcome, reason string) error {
	clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	err := pgx.BeginTxFunc(clean, r.executor.pool, readCommitted, func(tx pgx.Tx) error {
		tag, err := tx.Exec(clean, `/* pg_sage executor */ UPDATE sage.action_log
    SET outcome=$4, rollback_reason=NULLIF($5,''), measured_at=now(),
        after_state=jsonb_build_object('deleted_rows', $2::bigint,
                                       'retention_run_id', $3::bigint)
    WHERE id=$1 AND outcome='pending'`, id, r.outcome.Deleted, r.outcome.RunID,
			outcome, reason)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errors.New("retention receipt changed")
		}
		return settleAttempt(clean, tx, r.attempt, id, nil)
	})
	if err != nil {
		return r.executor.unrecorded(clean, r.attempt, err)
	}
	RecordOutcome(r.executor.databaseName, OutcomeClass("retention_delete", ""), outcome)
	return nil
}

func (r *retentionRun) recordSuccess(ctx context.Context, actionID int64) error {
	e, o := r.executor, r.outcome
	if err := r.settleCommitted(ctx, actionID, "success", ""); err != nil {
		return err
	}
	reason := fmt.Sprintf("retention batch verified: %d rows within the reviewed bound "+
		"of %d, all inside the declared predicate", o.Deleted, r.maxRows())
	j := retentionVerdict(o.Deleted, r.request.Candidates, nil)
	if _, err := finalizeActionVerification(ctx, e.pool, actionID,
		verificationVerdictFor(j.Verdict), reason); err != nil {
		e.logFn("executor", "record retention verification for action %d: %v", actionID, err)
	}
	r.recordOutcome(ctx, actionID, j)
	return nil
}
