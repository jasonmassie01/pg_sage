//go:build integration

package main

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture/workload"
)

// No prebuilt grade, decision, approval, action or verdict. The finding
// producer and provider are controlled inputs. PG supplies the plans, query
// IDs, buffer usage, elapsed time, epochs and call counts throughout.
func TestScheduledPilotMeasuresRealWorkload(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	f := workload.New(t)
	f.Config.SchemaLint.Enabled = false
	f.Config.Review.DeepReview.ProposalsEnabled = true
	f.Config.Review.ModelRuns = 1
	rt := &databaseRuntime{spec: databaseRuntimeSpec{
		Name: f.Database, Scope: f.Database, Pool: f.Pool},
		ctx: ctx, workers: &sync.WaitGroup{}, cfg: f.Config, provider: "postgres"}
	hits := attachReviewProvider(t, rt)
	var empty bool
	err := f.Pool.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM sage.review_run)
 AND NOT EXISTS(SELECT FROM sage.plan) AND NOT EXISTS(SELECT FROM sage.action_log)`).Scan(&empty)
	if err != nil || !empty {
		t.Fatalf("seeded review or action before scheduling: empty=%v %v", empty, err)
	}
	runScheduledPilot(t, ctx, rt)
	v := f.Decision(t)
	if v.Plan == nil || v.Usage.Runs != 1 || hits.Load() != 2 || v.Pack == "" {
		t.Fatalf("scheduled review missing plan or controlled model usage: %+v", v)
	}
	checkReviewTrace(t, v)
	f.ApproveAndMeasure(t, v, v.Plan, pilotApproval(t, rt, v))
	got, err := coordinator.ByID(ctx, f.Pool, f.Database, v.RunID)
	if err != nil || got == nil || got.RunID != v.RunID || got.Plan == nil ||
		got.Plan.PlanID != v.Plan.PlanID || got.Plan.PlanHash != v.Plan.PlanHash ||
		got.Plan.ActionID == nil || got.Plan.Status != "completed" || got.Plan.Verdict != "improved" ||
		!json.Valid(got.Plan.Measurement) || got.Discovery.QueryID != v.Discovery.QueryID {
		t.Fatalf("scheduled result lost the original run, target or outcome: %+v %v", got, err)
	}
	t.Logf("CHECK-08 scheduler run %d, HTTP approval, retained action %d and measured result",
		got.RunID, *got.Plan.ActionID)
}
