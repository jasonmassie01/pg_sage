package executor

import (
	"context"
	"errors"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/notify"
)

// recordFindingFailure closes the verification of a finding's failed run and
// tells about it.
func (e *Executor) recordFindingFailure(
	ctx context.Context, f analyzer.Finding, actionID int64, execErr error,
) {
	_, _ = finalizeActionVerification(ctx, e.pool, actionID, "failed", execErr.Error())
	if errors.Is(execErr, ErrLockNotAvailable) {
		e.logFn("executor", "lock timeout for %q on %s — circuit-breaking table",
			f.Title, f.ObjectIdentifier)
		e.noteRecentAction(f.ObjectIdentifier)
	}
	e.logFn("executor", "execution failed for %q: %v", f.Title, execErr)
	e.dispatchEvent(ctx, notify.ActionFailedEvent(
		f.Title, f.RecommendedSQL, e.databaseName, execErr.Error()))
}

// finishFinding notifies and writes the audit justification. A config
// change is reloaded and read back by settleConfigChange.
func (e *Executor) finishFinding(ctx context.Context, f analyzer.Finding, actionID int64) {
	e.notifyPostDDL(ctx, f.RecommendedSQL)
	e.logFn("executor", "executed %q (action %d)", f.Title, actionID)
	e.dispatchEvent(ctx, notify.ActionExecutedEvent(
		f.Title, f.RecommendedSQL, e.databaseName))
	e.noteRecentAction(f.ObjectIdentifier)
	// Async so LLM latency never blocks the cycle; WithoutCancel so it
	// survives the execution deadline.
	if e.justifier != nil {
		go e.justifyAndStore(context.WithoutCancel(ctx), actionID, f)
	}
}
