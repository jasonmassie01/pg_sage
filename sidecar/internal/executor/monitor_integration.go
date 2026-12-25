//go:build integration

package executor

import (
	"context"
	"time"
)

// MonitorAtForIntegration resumes the real monitor with its normal policy,
// minimum call count and cap against an accelerated database clock. The
// caller supplies only the execution identity and time, never a verdict.
func (e *Executor) MonitorAtForIntegration(ctx context.Context, actionID int64, sql string,
	at time.Time) {
	cfg := e.actionRollbackConfig(actionID, sql)
	cfg.clock = func(context.Context) (time.Time, error) { return at, nil }
	MonitorAndRollback(ctx, e.pool, actionID, "", cfg, e.logFn, e.shutdownCh)
}
