package executor

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/change"
	"github.com/pg-sage/sidecar/internal/store"
	"github.com/pg-sage/sidecar/internal/value"
)

// RollbackAction executes the stored rollback SQL for an action log row.
// The row is claimed with a compare-and-set so a concurrent monitor cannot
// repeat or overwrite the rollback; index rollbacks run CONCURRENTLY under
// the lock timeout, and GUC rollbacks are reloaded.
func (e *Executor) RollbackAction(
	ctx context.Context,
	actionID int64,
	reason string,
) error {
	if e.pool == nil {
		return fmt.Errorf("rollback of action %d: no database", actionID)
	}
	if err := checkRecoveryAttempt(ctx, e.pool, actionID); err != nil {
		return err
	}
	replace := e.isReplaceAction(ctx, actionID)
	gate := operatorReviewFrom(ctx)
	if gate != nil && replace != (gate.Kind == ActionTypeReplaceIndex) {
		return ErrRollbackChanged
	}
	if replace {
		return e.RollbackIndexReplace(ctx, actionID, reason)
	}
	rollbackSQL, err := e.loadRollbackSQL(ctx, actionID)
	if err != nil {
		return err
	}
	if gate != nil && gate.Reverse != rollbackSQL {
		return ErrRollbackChanged
	}
	if rollbackSQL, err = scopeHintRollback(ctx, e.pool, actionID, rollbackSQL); err != nil {
		return fmt.Errorf("rollback refused: %w", err)
	}
	release, err := e.acquireDDLSlot(ctx)
	if err != nil {
		return err
	}
	defer release()
	runCtx, cancel := e.detachedDDLContext(ctx, concurrentIndexRollbackSQL(rollbackSQL))
	defer cancel()
	// Hard stops and recovery rules still apply to the reviewed execution.
	if err := recoveryGuard(runCtx, e.pool, actionID, rollbackSQL); err != nil {
		return fmt.Errorf("rollback refused: %w", err)
	}
	decision := e.authorizeRollback(runCtx, actionID, rollbackSQL, true)
	if decision.Decision != PolicyDecisionExecute {
		return operatorRollbackRefusal(decision)
	}
	if err := e.claimOperatorRollback(runCtx, actionID); err != nil {
		return err
	}
	return e.runClaimedRollback(runCtx, actionID, rollbackSQL, reason, decision)
}

func (e *Executor) runClaimedRollback(
	ctx context.Context, actionID int64, rollbackSQL, reason string,
	decision ActionPolicyDecision,
) error {
	cfg := e.rollbackMonitorConfig(nil)
	cfg.Acquire = nil // the caller already holds the DDL slot
	cfg.recoveryAction = actionID
	cfg.LockTimeoutMs = rollbackLockTimeoutMS(rollbackSQL, cfg.LockTimeoutMs,
		decision.LockCeilingMS)
	if strings.TrimSpace(reason) == "" {
		reason = "manual rollback"
	}
	cfg.recoveryReason, cfg.recoveryDecision = reason, decision.DecisionID
	_, execErr := executeRollbackSQL(ctx, e.pool, rollbackSQL, cfg)
	if execErr != nil {
		if needsReconciliation(execErr) {
			e.logFn("executor", "action %d: rolled_back outcome requires reconciliation: %v",
				actionID, execErr)
			return fmt.Errorf("rollback outcome not recorded: %w", execErr)
		}
		_ = recordActionOutcome(ctx, e.pool, e.logFn, actionID, "rollback_failed",
			"manual rollback failed: "+execErr.Error())
		return fmt.Errorf("executing rollback SQL: %w", execErr)
	}
	_, _ = value.NewPostgresRepository(e.pool).ZeroCreditOnRevert(ctx, actionID, "rolled_back")
	return nil
}

func (e *Executor) loadRollbackSQL(ctx context.Context, actionID int64) (string, error) {
	var rollbackSQL *string
	var outcome string
	var category, reason string
	err := e.pool.QueryRow(ctx,
		`/* pg_sage executor */ SELECT a.rollback_sql, a.outcome, COALESCE(f.category,''),
       COALESCE(a.rollback_reason, '')
 FROM sage.action_log a LEFT JOIN sage.findings f ON f.id=a.finding_id WHERE a.id = $1`,
		actionID,
	).Scan(&rollbackSQL, &outcome, &category, &reason)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", fmt.Errorf("action not found")
		}
		return "", fmt.Errorf("loading action %d: %w", actionID, err)
	}
	if category == "sre_maintenance" && statisticsRun(ctx) == nil {
		return "", fmt.Errorf("SRE maintenance rollback requires its typed runner")
	}
	if change.FromAction(outcome, "").Result == "undone" {
		return "", fmt.Errorf("action already rolled back")
	}
	if !change.FromAction(outcome, "").CanUndo() {
		return "", fmt.Errorf("action is not in a reversible state (%s)", outcome)
	}
	if err := refusedRevertRetry(outcome, reason); err != nil {
		return "", err
	}
	if rollbackSQL == nil || strings.TrimSpace(*rollbackSQL) == "" {
		return "", fmt.Errorf("action has no rollback SQL")
	}
	if err := RejectSignalRollback(*rollbackSQL); err != nil {
		return "", err
	}
	if err := ValidateExecutorSQL(*rollbackSQL); err != nil {
		return "", fmt.Errorf("rollback SQL validation: %w", err)
	}
	return *rollbackSQL, nil
}

func (e *Executor) claimRollback(ctx context.Context, actionID int64) bool {
	if q, ok := ctx.Value(approvedProposalKey{}).(store.QueuedAction); ok &&
		(IsDropRestoreCard(q) || IsRevertCard(q)) {
		claimed, err := store.NewActionStore(e.pool).ClaimApprovedRecovery(ctx, q, actionID)
		if err != nil {
			e.logFn("rollback", "claim approved recovery of action %d: %v", actionID, err)
		}
		return claimed
	}
	tag, err := e.pool.Exec(ctx, `/* pg_sage executor */ UPDATE sage.action_log
		SET outcome = 'rolling_back', measured_at = now()
		WHERE id = $1 AND outcome IN ('success','monitoring','pending','interrupted',
		 'unverifiable','verification_expired','applied_pending_restart',
		 'rollback_failed','rollback_skipped','rollback_withheld')`, actionID)
	return err == nil && tag.RowsAffected() == 1
}
