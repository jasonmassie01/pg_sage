package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/review/modelpass"
	"github.com/pg-sage/sidecar/internal/review/report"
	"github.com/pg-sage/sidecar/internal/review/trigger"
	"github.com/pg-sage/sidecar/internal/schema"
)

// Each test gets an empty review and action ledger in its own disposable DB.
// The scheduler owns grading, handoff, investigation and trigger consumption.
func boundaryRuntime(t *testing.T, name string) *databaseRuntime {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	t.Cleanup(cancel)
	rt := reviewRuntime(t, ctx, name, true)
	p := rt.spec.Pool
	if err := schema.MigrateConfigSchema(ctx, p); err != nil {
		t.Fatal(err)
	}
	rt.spec.Name = p.Config().ConnConfig.Database
	rt.cfg.Review.DeepReview.Enabled = true
	rt.cfg.Review.DeepReview.ProposalsEnabled = true
	rt.cfg.Review.ModelRuns = 1
	rt.cfg.Trust.Level = "advisory"
	rt.cfg.Verify.WindowMinutes = 5
	rt.cfg.Safety.DDLTimeoutSeconds = 60
	var pristine bool
	err := p.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM sage.review_run)
 AND NOT EXISTS(SELECT FROM sage.review_investigation)
 AND NOT EXISTS(SELECT FROM sage.review_candidate)
 AND NOT EXISTS(SELECT FROM sage.review_proposal)
 AND NOT EXISTS(SELECT FROM sage.plan)`).Scan(&pristine)
	if err != nil || !pristine {
		t.Fatalf("unexpected pre-seeded review, pristine=%v err=%v", pristine, err)
	}
	noReviewEffect(t, rt)
	return rt
}

func noReviewEffect(t *testing.T, rt *databaseRuntime) {
	t.Helper()
	var clean bool
	err := rt.spec.Pool.QueryRow(rt.ctx, `SELECT NOT EXISTS(SELECT FROM sage.plan_approval)
 AND NOT EXISTS(SELECT FROM sage.action_queue)
 AND NOT EXISTS(SELECT FROM sage.execution_attempt)
 AND NOT EXISTS(SELECT FROM sage.action_log)
 AND to_regclass('public.pilot_ops_region') IS NULL`).Scan(&clean)
	if err != nil || !clean {
		t.Fatalf("unexpected approval, queue, attempt or effect, clean=%v err=%v", clean, err)
	}
}

// Leave all production scheduler sources installed. A pre-upgrade event is due
// immediately and its target major distinguishes successive requests on one DB.
func scheduleBoundary(t *testing.T, rt *databaseRuntime, major int) *coordinator.View {
	t.Helper()
	db, ctx := rt.spec.Name, rt.ctx
	store := trigger.NewStore(rt.spec.Pool)
	trigger.Default.Register(db, store, rt.cfg.Review.LargeTableBytes)
	defer trigger.Default.Unregister(db, store)
	when := time.Now()
	for range 2 {
		if err := trigger.Default.PreUpgrade(ctx, db, major, "pg_upgrade", when); err != nil {
			t.Fatal(err)
		}
	}
	res, err := rt.reviewScheduler(store).Tick(ctx)
	if err != nil || res.RunID <= 0 || res.Resumed || res.Busy {
		t.Fatalf("scheduler did not start a new review: %+v %v", res, err)
	}
	v, err := coordinator.ByID(ctx, rt.spec.Pool, db, res.RunID)
	if err != nil || v == nil || v.RunID != res.RunID {
		t.Fatalf("no investigation for scheduled run %d: %v", res.RunID, err)
	}
	why, err := store.WhyNow(ctx, res.RunID)
	var scheduled int
	for _, tr := range why {
		if tr.Kind == trigger.KindPreUpgrade && tr.Detail["target_major"] == float64(major) &&
			(tr.State == trigger.StateConsumed || tr.State == trigger.StateCoalesced) {
			scheduled++
		}
	}
	if err != nil || scheduled != 1 {
		t.Fatalf("scheduled receipts for review %d=%d, err=%v", res.RunID, scheduled, err)
	}
	requireReviewStage(t, v, "grade", "done")
	noReviewEffect(t, rt)
	return v
}

func requireReviewStage(t *testing.T, v *coordinator.View, name, state string) coordinator.Stage {
	t.Helper()
	for _, s := range v.Stages {
		if s.Name == name && s.State == state {
			return s
		}
	}
	t.Fatalf("missing %s=%s on run %d (%s)", name, state, v.RunID, v.State)
	return coordinator.Stage{}
}

func requireReviewFailure(t *testing.T, v *coordinator.View, name, class string, retry bool) {
	t.Helper()
	s := requireReviewStage(t, v, name, "failed")
	var failure struct {
		Class     string `json:"error_class"`
		Phase     string `json:"phase"`
		Retryable *bool  `json:"retryable"`
	}
	if err := json.Unmarshal(s.Output, &failure); err != nil || failure.Class != class ||
		failure.Retryable == nil || *failure.Retryable != retry || s.Reason == "" ||
		(name == "failure" && failure.Phase != "discovery") {
		t.Fatalf("missing scoped %s failure: %+v err=%v", name, failure, err)
	}
}

func steadyHours(t *testing.T, rt *databaseRuntime) {
	t.Helper()
	// A high-volume third hour must not enter a two-hour read. Epoch and
	// call-count coverage are valid for both recent hours.
	tag, err := rt.spec.Pool.Exec(rt.ctx, `INSERT INTO sage.query_rollup_hourly
 (queryid,hour,calls,exec_ms,rows,shared_blks_hit,shared_blks_read,temp_blks_read,
  temp_blks_written,wal_bytes,epoch_break,pairs)
 SELECT 42,date_trunc('hour',now())-n*interval '1 hour',calls,2*calls,1,0,0,0,0,0,false,5
 FROM (VALUES (1,40),(2,20),(3,9000)) AS samples(n,calls)`)
	if err != nil || tag.RowsAffected() != 3 {
		t.Fatalf("hourly telemetry rows=%d err=%v", tag.RowsAffected(), err)
	}
}

func requireNoChanges(t *testing.T, rt *databaseRuntime, v *coordinator.View) {
	t.Helper()
	if v.State != "concluded" || v.Pack == "" || v.Plan != nil || v.Discovery.Pilot != nil ||
		v.Discovery.QueryID != "42" || v.Discovery.Ratio != 1 || v.Discovery.Calls != 40 ||
		v.Discovery.PriorCalls != 20 || v.RemainingCalls >= rt.cfg.Review.DeepReview.MaxToolCalls {
		t.Fatalf("run %d missing measured no-change decision: %s", v.RunID, v.State)
	}
	requireReviewStage(t, v, "discovery", "done")
	requireReviewStage(t, v, "decision", "done")
	requireCurrentGenerators(t, rt, v, 7)
	s := requireReviewStage(t, v, "candidates", "done")
	var valid bool
	err := rt.spec.Pool.QueryRow(rt.ctx, `SELECT
 (SELECT count(*) FROM sage.review_stage_run WHERE run_id=$1
  AND stage IN ('autovacuum','indexes','capacity','config','planstability',
                'connections','schemadebt') AND state IN ('partial','done'))=7
 AND NOT EXISTS(SELECT FROM sage.review_candidate WHERE run_id=$1)
 AND EXISTS(SELECT FROM sage.review_plan WHERE run_id=$1 AND plan_id IS NULL)
 AND NOT EXISTS(SELECT FROM sage.review_proposal)
 AND NOT EXISTS(SELECT FROM sage.plan)`, v.RunID).Scan(&valid)
	if err != nil || !valid || string(s.Output) != "0" {
		t.Fatalf("missing generator, candidate or decision evidence: %s %v %v", s.Output, valid, err)
	}
}

func requireDiscovery(t *testing.T, rt *databaseRuntime, v *coordinator.View) {
	t.Helper()
	requireNoChanges(t, rt, v)
	requireReviewStage(t, v, "model", "done")
	requireReviewStage(t, v, "history_1", "done")
	checkReviewTrace(t, v)
	runs, err := modelpass.NewStore(rt.spec.Pool).ListRuns(rt.ctx, v.RunID)
	if err != nil || len(runs) != 1 || runs[0].Status != "done" ||
		runs[0].PromptVersion != modelpass.DiscoveryVersion || runs[0].Model != "local-review" ||
		runs[0].PackHash == "" || v.Usage.Runs != 1 || v.RemainingTokens != 0 {
		t.Fatalf("run %d lacks a successful discovery receipt, count=%d err=%v",
			v.RunID, len(runs), err)
	}
}

func TestScheduledZeroCandidateDiscovery(t *testing.T) {
	rt := boundaryRuntime(t, "empty_discovery")
	hits := attachReviewProvider(t, rt)
	steadyHours(t, rt)
	v := scheduleBoundary(t, rt, 18)
	requireDiscovery(t, rt, v)
	requireStageSkips(t, v, "not_applicable", "no supported index proposal", "proposal")
	if hits.Load() != 2 {
		t.Fatalf("expected history and final answer, got %d calls", hits.Load())
	}
}

func TestScheduledReviewExhaustsReadBudget(t *testing.T) {
	rt := boundaryRuntime(t, "exhaustion")
	rt.cfg.Review.DeepReview.MaxToolCalls = 1
	hits := attachReviewProvider(t, rt)
	v := scheduleBoundary(t, rt, 18)
	requireReviewStage(t, v, "discovery", "partial")
	requireStageSkips(t, v, "budget", coordinator.ErrBudget.Error(), "pack", "indexes",
		"capacity", "autovacuum", "config", "connections", "planstability", "schemadebt",
		"candidates", "model", "experiment", "decision", "proposal")
	if v.State != "inconclusive" || v.RemainingCalls != 0 || v.Pack != "" || v.Plan != nil ||
		v.Reason != coordinator.ErrBudget.Error() || v.Usage.Runs != 0 ||
		v.RemainingTokens != rt.cfg.Review.DeepReview.MaxTokens {
		t.Fatalf("budget exhausted but state=%s calls=%d tokens=%d", v.State,
			v.RemainingCalls, v.RemainingTokens)
	}
	if err := rt.deepCoordinator().Resume(rt.ctx); err != nil {
		t.Fatal(err)
	}
	got, err := coordinator.ByID(rt.ctx, rt.spec.Pool, rt.spec.Name, v.RunID)
	if err != nil || got == nil || got.Revision != v.Revision || got.RemainingCalls != 0 ||
		got.State != "inconclusive" || hits.Load() != 0 {
		t.Fatalf("reclaimed exhausted reservation, requests=%d err=%v", hits.Load(), err)
	}
	noReviewEffect(t, rt)
}

// The timeout belongs to this client, not to the whole scheduler context.
// Drain the request so the HTTP server sees cancellation on client timeout.
func timeoutProvider(t *testing.T) (*llm.Client, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Errorf("read model request: %v", err)
			return
		}
		hits.Add(1)
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
			t.Error("provider never saw the request deadline")
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv.Close)
	cfg := config.LLMConfig{Enabled: true, Endpoint: srv.URL, APIKey: randomSuffix(t),
		Model: "slow-review", TimeoutSeconds: 1, TokenBudgetDaily: 100000}
	return llm.New(&cfg, func(string, string, ...any) {}), &hits
}

func TestScheduledReviewTimeoutAndPermittedFallback(t *testing.T) {
	rt := boundaryRuntime(t, "timeout")
	steadyHours(t, rt)
	alternate := attachReviewProvider(t, rt)
	rt.generalLLM = rt.llmManager.Review
	primary, timed := timeoutProvider(t)
	rt.llmManager = llm.NewManager(rt.generalLLM, nil, false).WithReview(primary)
	rt.cfg.LLM.ReviewLLM.FallbackToGeneral = true
	rt.cfg.Review.ModelRuns = 3
	rt.cfg.Review.DeepReview.MaxTokens = 99999
	v := scheduleBoundary(t, rt, 16)
	requireNoChanges(t, rt, v)
	requireReviewFailure(t, v, "model", "timeout", true)
	requireDeterministic(t, v, report.PassFailed)
	runs, err := modelpass.NewStore(rt.spec.Pool).ListRuns(rt.ctx, v.RunID)
	if err != nil || len(runs) != 3 || timed.Load() != 3 || !primary.IsCircuitOpen() ||
		alternate.Load() != 0 || v.RemainingTokens != 0 {
		t.Fatalf("timeouts=%d fallback=%d receipts=%d err=%v", timed.Load(),
			alternate.Load(), len(runs), err)
	}
	for _, r := range runs {
		if r.Model != "slow-review" || r.Status != "failed" || r.ErrorClass != "timeout" {
			t.Fatalf("wrong failure on attempt %d: %s/%s", r.Attempt, r.Status, r.ErrorClass)
		}
	}

	// A new reservation can select the healthy client only under explicit policy.
	rt.cfg.Review.ModelRuns = 1
	rt.cfg.LLM.ReviewLLM.FallbackToGeneral = false
	denied := scheduleBoundary(t, rt, 17)
	requireNoChanges(t, rt, denied)
	requireDeterministic(t, denied, report.PassSkipped)
	if denied.Usage.Runs != 0 || alternate.Load() != 0 || timed.Load() != 3 {
		t.Fatal("contacted a disallowed fallback or retried an open circuit")
	}
	rt.cfg.LLM.ReviewLLM.FallbackToGeneral = true
	allowed := scheduleBoundary(t, rt, 18)
	requireDiscovery(t, rt, allowed)
	if v.RunID == denied.RunID || denied.RunID == allowed.RunID ||
		timed.Load() != 3 || alternate.Load() != 2 {
		t.Fatalf("bad fallback routing: primary=%d alternate=%d", timed.Load(), alternate.Load())
	}
}

func requireDeterministic(t *testing.T, v *coordinator.View, state report.PassStatus) {
	t.Helper()
	s := requireReviewStage(t, v, "model", string(state))
	var out struct {
		Analysis report.Report `json:"analysis"`
	}
	if err := json.Unmarshal(v.Report, &out); err != nil || strings.TrimSpace(s.Reason) == "" ||
		out.Analysis.Consensus != report.ConsensusDeterministic || len(out.Analysis.Sections) != 8 ||
		out.Analysis.ModelPass != state || out.Analysis.RunsDone != 0 {
		t.Fatalf("missing deterministic fallback and reason on review %d: %v", v.RunID, err)
	}
}
