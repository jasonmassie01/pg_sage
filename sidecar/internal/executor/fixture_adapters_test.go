package executor

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/recommendation"
)

// Exercise individual admission, SQL and journal paths with fixture inputs.

// prepareAndRunFinding runs the finding's SQL. For a config change it
// first captures the prior state and replaces the proposed rollback with
// the one that restores it (G-P0-1); without a faithful rollback the
// change does not run, and the attempt fails like any other. A DROP
// INDEX's re-create rollback is re-rendered under the pinned search_path.
func (e *Executor) prepareAndRunFinding(
	ctx context.Context, f *analyzer.Finding, beforeState map[string]any,
	decision ActionPolicyDecision,
) (*configChange, error) {
	config, err := e.prepareFinding(ctx, f, beforeState)
	if err != nil {
		return nil, err
	}
	return config, e.runFindingSQLRecorded(ctx, *f, decision, beforeState)
}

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

// authorizeCreatedIndexRevert asks the standing gate to authorize dropping
// an index this executor created (identity already verified), using the
// revert contract rather than the approval-gated unused-index drop.
func (e *Executor) authorizeCreatedIndexRevert(ctx context.Context, dropSQL, target string) bool {
	_, ok := e.createdIndexRevertDecision(ctx, dropSQL, target)
	return ok
}

// ExecStatistics runs a pg_sage CREATE STATISTICS and the ANALYZE that
// builds it in one transaction under statement_timeout (per statement)
// and lock_timeout: a failure of either leaves nothing behind.
func ExecStatistics(
	ctx context.Context, pool *pgxpool.Pool, sql string, timeout time.Duration,
	opts ...DDLOption,
) error {
	return (&Executor{pool: pool}).execStatisticsRecorded(ctx, sql, timeout, nil, opts...)
}
