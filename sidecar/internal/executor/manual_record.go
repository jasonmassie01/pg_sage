package executor

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/pg-sage/sidecar/internal/recommendation"
	"github.com/pg-sage/sidecar/internal/store"
)

// logManualAction records a manually-triggered action.
func (e *Executor) logManualAction(
	ctx context.Context,
	findingID int, sql, rollbackSQL string,
	beforeState map[string]any,
	execErr error, approvedBy *int,
) int64 {
	return e.logManualActionWithDecision(ctx, findingID, sql, rollbackSQL,
		beforeState, execErr, approvedBy, 0, nil)
}

// logManualActionWithDecision records a manual action linked to its
// operator decision and stamped with the executor's database identity,
// together with the claimed recommendation's outcome when claim is set.
func (e *Executor) logManualActionWithDecision(
	ctx context.Context,
	findingID int, sql, rollbackSQL string,
	beforeState map[string]any,
	execErr error, approvedBy *int, decisionID int64,
	claim *recommendation.Claim,
) int64 {
	id, err := e.recordManualAction(ctx, findingID, sql, rollbackSQL, beforeState, execErr,
		approvedBy, decisionID, claim)
	if err != nil {
		e.logFn("executor", "failed to log manual action: %v", err)
	}
	return id
}

func (e *Executor) recordManualAction(
	ctx context.Context, findingID int, sql, rollbackSQL string, beforeState map[string]any,
	execErr error, approvedBy *int, decisionID int64, claim *recommendation.Claim,
) (int64, error) {
	beforeJSON, _ := json.Marshal(beforeState)
	outcome := actionOutcome(execErr)
	reason := ""
	if execErr != nil {
		reason = execErr.Error()
	}
	rollbackSQL = storedRollbackSQL(sql, rollbackSQL)
	actionID, err := e.recordWithAttempt(ctx, beforeState, claim, execErr,
		func(q actionLogWriter) (int64, error) {
			var id int64
			err := q.QueryRow(ctx,
				`/* pg_sage executor */ INSERT INTO sage.action_log
				 (action_type, finding_id, sql_executed, rollback_sql,
				  before_state, outcome, approved_by, approved_at, decision_id, database_id,
				  rollback_reason)
				 VALUES ($1, $2, $3, $4, $5, $6, $7::int,
				  CASE WHEN $7::int IS NOT NULL THEN now() ELSE NULL END,
				  NULLIF($8::bigint, 0), $9::bigint, NULLIF($10, ''))
				 RETURNING id`,
				categorizeAction(sql), findingID, sql,
				store.NilIfEmpty(rollbackSQL), beforeJSON, outcome,
				approvedBy, decisionID, e.databaseIDValue(), reason,
			).Scan(&id)
			return id, err
		})
	if err != nil {
		return 0, fmt.Errorf("record manual action: %w", err)
	}
	RecordOutcome(e.databaseName, OutcomeClass(categorizeAction(sql), sql), outcome)
	if outcome != "failed" && beforeState[attemptKey] == nil {
		e.markFindingActioned(ctx, int64(findingID), actionID)
	}
	return actionID, nil
}
