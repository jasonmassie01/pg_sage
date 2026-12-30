package executor

import (
	"context"
	"fmt"

	"github.com/pg-sage/sidecar/internal/analyzer"
)

// runFindingSQL executes the finding's statement with its statement
// timeout and the decision's lock timeout.
func (e *Executor) runFindingSQL(
	ctx context.Context, f analyzer.Finding, decision ActionPolicyDecision,
) error {
	return e.runFindingSQLRecorded(ctx, f, decision, nil)
}

// runFindingSQLRecorded is runFindingSQL that records a failed
// CONCURRENTLY statement's remnant cleanup in beforeState.
func (e *Executor) runFindingSQLRecorded(
	ctx context.Context, f analyzer.Finding, decision ActionPolicyDecision,
	beforeState map[string]any,
) error {
	sql := f.RecommendedSQL
	if f.Category == validationKind || f.Detail["source"] == validationSource {
		return ErrValidationUnavailable
	}
	if err := e.checkGUCValueSafety(ctx, sql); err != nil {
		return err
	}
	lockOpt := e.lockOption(sql, decision)
	switch {
	case ActionTypeForSQL(sql) == "retire_query_hint":
		return e.removeHint(ctx, sql, beforeState, lockOpt)
	case roleBudgetActionType(sql) != "":
		return e.execRoleBudget(ctx, sql, beforeState, e.ddlTimeoutFor(sql),
			e.lockTimeoutMS(sql, decision))
	case categorizeAction(sql) == "create_statistics":
		return e.execStatisticsRecorded(ctx, sql, e.ddlTimeoutFor(sql),
			beforeState, lockOpt)
	case categorizeAction(sql) == "analyze":
		return e.executeAnalyze(ctx, sql, beforeState, decision)
	case statementRunsTopLevel(sql):
		return e.execConcurrentDDL(ctx, sql, beforeState, lockOpt)
	default:
		return ExecInTransaction(ctx, e.actionDB(), sql, e.ddlTimeoutFor(sql), lockOpt)
	}
}

// watchVerifiedCreate hands a created index to the durable verification
// engine, which retains or reverts it.
func (e *Executor) watchVerifiedCreate(
	ctx context.Context, verified verifiedIndexAction, actionID int64,
) {
	verified.WatchID = fmt.Sprintf("index-action-%d", actionID)
	if err := e.indexVerification.WatchApplied(
		context.WithoutCancel(ctx), verified, actionID,
	); err != nil {
		e.logFn("executor", "index verification failed for action %d: %v", actionID, err)
	}
}

// monitorFinding starts the verification monitor for a reversible action
// (and for REINDEX / CREATE STATISTICS, watched without one), or verifies
// VACUUM/ANALYZE by its metric at once. The monitor is detached from the
// execution deadline; Shutdown aborts it.
func (e *Executor) monitorFinding(ctx context.Context, f analyzer.Finding, actionID int64) {
	if actionID <= 0 {
		return
	}
	if f.RollbackSQL == "" && !monitoredWithoutRollback(f.RecommendedSQL) {
		e.verifyImmediate(ctx, actionID)
		return
	}
	monitorCfg := e.findingMonitorConfig(f, actionID)
	e.startRollbackMonitor(func() {
		MonitorAndRollback(
			context.WithoutCancel(ctx), e.pool, actionID, f.RollbackSQL,
			monitorCfg, e.logFn, e.shutdownCh,
		)
	})
}
