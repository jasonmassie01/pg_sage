//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture/seed"
	"github.com/pg-sage/sidecar/internal/verify"
)

// The generic monitor sees better duration on the approved query. The plan
// lacks the snapshots it needs to judge its block guardrail. The two real
// verifiers must disagree, with neither a supplied verdict nor a fake queue.
func TestScheduledReviewInsufficientMeasurement(t *testing.T) {
	rt := boundaryRuntime(t, "sparse_measurement")
	rt.cfg.Verify.WindowMinutes = 60
	v := scheduledProposal(t, rt)
	p, ctx, db := rt.spec.Pool, rt.ctx, rt.spec.Name
	var now time.Time
	if err := p.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		t.Fatal(err)
	}
	epoch := now.Add(-2 * time.Hour)
	monitorIntervals(t, rt, epoch, now.Add(-31*time.Minute), 0, 30)
	engine := pilotfixture.Engine(t, p, rt.cfg, db, &now)
	tick := func() {
		if err := engine.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	tick()
	noReviewEffect(t, rt)
	step := approveSparsePilot(t, rt, v, tick)
	id, cut := *step.Runtime.ActionLogID, *step.Runtime.ExecutedAt
	monitorIntervals(t, rt, epoch, cut.Add(45*time.Second), 31, 60)
	now = cut.Add(35 * time.Minute)
	tick()
	measureGenericSafety(t, rt, now, id)
	tick()
	tick()
	// A fresh engine must leave the halted step to the operator.
	if err := pilotfixture.Engine(t, p, rt.cfg, db, &now).Tick(ctx); err != nil {
		t.Fatal(err)
	}
	got := scheduledAdmin(t, rt).read(t, v.RunID, "concluded")
	if got.Plan == nil || got.Plan.PlanID != v.Plan.PlanID || got.Plan.ActionID == nil ||
		*got.Plan.ActionID != id || got.Plan.Status != "halted" || got.Plan.StepState != "halted" ||
		got.Plan.Verdict != "inconclusive" || got.Plan.PlanHash != v.Plan.PlanHash {
		t.Fatalf("missing linked halt after action %d: %+v", id, got.Plan)
	}
	requireSparseReason(t, got)
}

func approveSparsePilot(t *testing.T, rt *databaseRuntime, v *coordinator.View,
	tick func()) changeplan.Step {
	t.Helper()
	store := changeplan.NewStore(rt.spec.Pool)
	p, err := store.Get(rt.ctx, v.Plan.PlanID)
	if err != nil || p.PlanHash != v.Plan.PlanHash || len(p.Steps) != 1 ||
		p.Status != changeplan.StatusProposed || len(p.Steps[0].Guardrails) != 1 {
		t.Fatalf("missing approved contract for plan %d: %v", v.Plan.PlanID, err)
	}
	pilotApproval(t, rt, v)(p)
	tick()
	got, err := store.Get(rt.ctx, p.ID)
	if err != nil || len(got.Steps) != 1 || got.Steps[0].Runtime.State != changeplan.StateExecuted ||
		got.Steps[0].Runtime.ExecutedAt == nil || got.Steps[0].Runtime.ActionLogID == nil ||
		*got.Steps[0].Runtime.ActionLogID <= 0 {
		t.Fatalf("missing approved execution on plan %d: %v", p.ID, err)
	}
	return got.Steps[0]
}

// Supply only the cumulative query_store counters. Each interval represents
// four calls, 20 ms each before the change and 2 ms each afterwards.
func monitorIntervals(t *testing.T, rt *databaseRuntime, epoch, start time.Time, lo, hi int) {
	t.Helper()
	tag, err := rt.spec.Pool.Exec(rt.ctx, `INSERT INTO sage.query_store
 (captured_at,queryid,calls,total_exec_time,mean_exec_time,stats_epoch)
 SELECT $1::timestamptz+(n-$2::int)*interval '1 minute',$4::bigint,calls,ms,
  ms::float8/calls,$5::timestamptz
 FROM (SELECT i n,(i+1)*4 calls,least(i+1,31)*80+greatest(i-30,0)*8 ms
       FROM generate_series($2::int,$3::int)i) counts`,
		start, lo, hi, int64(-9223372036854775807), epoch)
	if err != nil || tag.RowsAffected() != int64(hi-lo+1) {
		t.Fatalf("insert safety samples: %v %v", tag, err)
	}
}

func measureGenericSafety(t *testing.T, rt *databaseRuntime, now time.Time, id int64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(rt.ctx, 15*time.Second)
	defer cancel()
	ex := executor.New(rt.spec.Pool, rt.cfg, time.Time{}, func(string, string, ...any) {})
	ex.MonitorAtForIntegration(ctx, id, seed.DDL, now)
	if err := ex.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	o, err := verify.NewOutcomeStore(rt.spec.Pool).Get(rt.ctx, id)
	comparison, _ := o.Evidence["comparison"].(map[string]any)
	if err != nil || o.Verdict != verify.OutcomeNeutral || o.DecidedAt == nil ||
		comparison["verdict"] != verify.OutcomeImproved || o.Observed.Before != 20 ||
		o.Observed.After != 2 {
		t.Fatalf("action %d lacks healthy generic comparison: %+v %v", id, o, err)
	}
}

func requireSparseReason(t *testing.T, v *coordinator.View) {
	t.Helper()
	var m struct {
		Reason  string                     `json:"reason"`
		General string                     `json:"general_verdict"`
		Targets map[string]json.RawMessage `json:"targets"`
	}
	want := fmt.Sprintf("insufficient samples for query %s", v.Discovery.QueryID)
	if err := json.Unmarshal(v.Plan.Measurement, &m); err != nil ||
		m.Reason != want || m.General != verify.OutcomeNeutral || len(m.Targets) != 0 {
		t.Fatalf("missing target-specific reason for insufficient evidence: %+v %v", m, err)
	}
}
