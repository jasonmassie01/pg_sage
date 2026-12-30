package executor

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/pg-sage/sidecar/internal/recommendation"
	"github.com/pg-sage/sidecar/internal/store"
)

func (e *Executor) recordManualAction(
	ctx context.Context, findingID int, sql, rollbackSQL string, beforeState map[string]any,
	execErr error, approvedBy *int, decisionID int64, claim *recommendation.Claim,
) (int64, error) {
	ctx, decidedAt, executed := validationReceiptContext(ctx, beforeState, sql)
	kind, outcome, after, err := manualResult(ctx, sql, beforeState, execErr)
	if err != nil {
		return 0, err
	}
	beforeJSON, _ := json.Marshal(beforeState)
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
				  rollback_reason, after_state, measured_at)
				 VALUES ($1, $2, $3, $4, $5, $6, $7::int,
				  CASE WHEN $7::int IS NOT NULL THEN COALESCE($12::timestamptz,now()) END,
				  NULLIF($8::bigint, 0), $9::bigint, NULLIF($10, ''), $11::jsonb,
				  CASE WHEN $11::jsonb IS NOT NULL THEN now() END)
				 RETURNING id`,
				kind, findingID, executed,
				store.NilIfEmpty(rollbackSQL), beforeJSON, outcome,
				approvedBy, decisionID, e.databaseIDValue(), reason, after, decidedAt,
			).Scan(&id)
			if err == nil && kind == validationKind {
				err = recordValidationCheck(ctx, q, id, outcome, reason)
			}
			return id, err
		})
	if err != nil {
		return 0, fmt.Errorf("record manual action: %w", err)
	}
	RecordOutcome(e.databaseName, OutcomeClass(kind, sql), outcome)
	if outcome != "failed" && beforeState[attemptKey] == nil {
		e.markFindingActioned(ctx, int64(findingID), actionID)
	}
	return actionID, nil
}

// A verified validation is final when the action, attempt and queue commit together.
// Its structural evidence never earns a workload improvement or an automatic undo.
func manualResult(ctx context.Context, sql string, before map[string]any,
	cause error) (string, string, []byte, error) {
	if _, ok := queuedValidation(ctx); !ok {
		return categorizeAction(sql), actionOutcome(cause), nil, nil
	}
	check, ok := before["validation_receipt"].(validationReceipt)
	delete(before, "validation_receipt")
	if !ok || (!check.Attempted && check.State == "failed") {
		check.State = "withheld"
	}
	if check.State == "unknown" || (cause == nil && (!check.Attempted || check.State != "validated")) {
		return "", "", nil, ErrIndeterminate
	}
	outcome := "failed"
	if cause == nil {
		outcome = "success"
	}
	after, err := json.Marshal(map[string]validationReceipt{"validation": check})
	return validationKind, outcome, after, err
}

func recordValidationCheck(ctx context.Context, q actionLogWriter, id int64,
	outcome, reason string) error {
	if outcome == "success" {
		reason = "The approved NOT NULL constraint was validated on the same column."
	}
	verified, err := writeActionVerification(ctx, q, id, outcome, reason)
	if err == nil && verified <= 0 {
		return fmt.Errorf("missing validation verification for action %d", id)
	}
	return err
}
