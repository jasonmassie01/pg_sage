package executor

import (
	"testing"
	"time"
)

// The checker obtains each row under an advisory lock. Other reconcilers
// use the same lock, exercised by rollback_reconcile_db_test.go.
func TestUndoUsesExecutedStatementBudget(t *testing.T) {
	cfg := resumeExecutorConfig()
	cfg.Safety.DDLTimeoutSeconds = 2
	cfg.Safety.IndexBuildTimeoutSeconds = 60
	ex := New(nil, cfg, time.Time{}, nopLog)
	m := ex.rollbackMonitorConfig(nil)
	for _, tc := range []struct {
		sql     string
		seconds int
	}{
		{"CREATE INDEX saved ON public.t (id)", 60},
		{"CREATE UNIQUE INDEX CONCURRENTLY saved ON public.t (id)", 60},
		{"DROP INDEX CONCURRENTLY public.saved", 2},
		{"ALTER DATABASE shop RESET work_mem", 2},
		{"", 2},
	} {
		if got := m.rollbackTimeout(tc.sql); got != time.Duration(tc.seconds)*time.Second {
			t.Errorf("%q budget %v", tc.sql, got)
		}
	}
}

func TestReconcilerDoesNotRaceLiveBuild(t *testing.T) {
	pool, ctx := requireDB(t)
	ex := stuckExecutor(t, pool)
	ex.cfg.Safety.DDLTimeoutSeconds = 2
	ex.cfg.Safety.IndexBuildTimeoutSeconds = 600
	sql := "CREATE INDEX long_index ON public.t (id)"
	id := insertStuckRollback(t, ctx, pool, "drop_index", sql, 2*time.Minute)
	if changed, err := ex.reconcileStuckRollback(ctx, id); changed || err != nil {
		t.Fatalf("premature reconciliation changed=%t err=%v", changed, err)
	}
	if outcome, _ := actionOutcomeFor(t, pool, id); outcome != "rolling_back" {
		t.Fatalf("long build overwritten %q", outcome)
	}
}
