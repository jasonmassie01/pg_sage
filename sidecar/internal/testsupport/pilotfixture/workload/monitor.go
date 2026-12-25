//go:build integration

package workload

import (
	"context"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture/seed"
	"github.com/pg-sage/sidecar/internal/verify"
)

// The normal action monitor reads cumulative query_store counters. Preserve
// the actual statement ID, epoch, elapsed time and calls of every PG sample.
func (f *Fixture) monitorSamples(t *testing.T, start time.Time, rows []liveSample) {
	t.Helper()
	for i, r := range rows {
		f.exec(t, `INSERT INTO sage.query_store(captured_at,queryid,calls,total_exec_time,
  mean_exec_time,stats_epoch) VALUES($1,$2,$3,$4,$5,$6)`,
			start.Add(time.Duration(i)*time.Minute), r.QueryID, r.Calls, r.TotalExecTime,
			r.TotalExecTime/float64(r.Calls), r.epoch)
	}
}

func (f *Fixture) checkMonitor(t *testing.T, actionID, id int64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ex := executor.New(f.Pool, f.Config, time.Time{}, func(_ string, msg string, args ...any) {
		t.Logf(msg, args...)
	})
	ex.MonitorAtForIntegration(ctx, actionID, seed.DDL, f.now)
	if err := ex.Shutdown(ctx); err != nil {
		t.Error(err)
	}
	o, err := verify.NewOutcomeStore(f.Pool).Get(t.Context(), actionID)
	comparison, _ := o.Evidence["comparison"].(map[string]any)
	if err != nil || o.Verdict != verify.OutcomeNeutral || o.DecidedAt == nil ||
		comparison["verdict"] != verify.OutcomeImproved ||
		o.Predicted.Predicts() || o.Tolerance != verify.ToleranceNoPrediction ||
		len(o.Predicted.TargetQueryIDs) != 1 || o.Predicted.TargetQueryIDs[0] != id ||
		o.Observed.Metric != verify.MetricMeanExecTime || o.Observed.Before <= 0 ||
		o.Observed.After <= 0 || o.Observed.ChangePct == nil || *o.Observed.ChangePct >= 0 {
		t.Fatalf("production monitor failed for statement %d: %+v, %v", id, o, err)
	}
	t.Logf("CHECK-07 production monitor measured statement %d: %s", id, o.Reason)
}

func (f *Fixture) checkReleased(t *testing.T) {
	t.Helper()
	ids, err := verify.NewPostgresStateStore(f.Pool, 1).OpenTargetIDs(t.Context())
	if err != nil || len(ids) != 0 {
		t.Fatalf("completed plan retained collector targets %v: %v", ids, err)
	}
}
