package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/api"
	"github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/review/modelpass"
	"github.com/pg-sage/sidecar/internal/review/trigger"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testsupport/pilotfixture"
)

// The provider answers only on loopback. Production clients parse its tool calls.
// Single-run test. Other tests exercise concurrent claims and context cancellation.
func TestScheduledReviewToHTTPApprovalAndMeasuredOutcome(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	rt := reviewRuntime(t, ctx, "scheduled_pilot", true)
	pool := rt.spec.Pool
	if err := schema.MigrateConfigSchema(ctx, pool); err != nil {
		t.Fatal(err)
	}
	rt.spec.Name = pool.Config().ConnConfig.Database
	rt.cfg.Review.DeepReview.Enabled = true
	rt.cfg.Review.ModelRuns = 1
	rt.cfg.Trust.Level = "advisory"
	rt.cfg.Verify.WindowMinutes = 5
	rt.cfg.Safety.DDLTimeoutSeconds = 60
	hits := attachReviewProvider(t, rt)
	pilotfixture.Seed(t, pool)
	runScheduledPilot(t, ctx, rt)
	v, err := coordinator.Latest(ctx, pool, rt.spec.Name)
	if err != nil || v == nil || v.State != "concluded" || v.Discovery.Pilot == nil ||
		v.Discovery.Pilot.Status != "proposed" || !v.Discovery.Pilot.AdvisoryOnly ||
		v.Discovery.Pilot.Proposal == nil || v.Discovery.Ratio != 2.5 || v.Pack == "" {
		t.Fatalf("no validated review decision: %+v %v", v, err)
	}
	runs, err := modelpass.NewStore(pool).ListRuns(ctx, v.RunID)
	if err != nil || hits.Load() != 2 || len(runs) != 1 || runs[0].Status != "done" ||
		runs[0].Model != "local-review" {
		t.Fatalf("model calls %d, receipts %d, error %v", hits.Load(), len(runs), err)
	}
	requireStageSkips(t, v, "disabled", "review.deep_review.proposals_enabled is off", "proposal")
	noReviewEffect(t, rt)
	if v.Plan != nil {
		t.Fatal("advice entered a plan before the operator request")
	}
	approve := pilotApproval(t, rt, v)
	id := pilotfixture.ApproveAndMeasure(t, pool, rt.cfg, rt.spec.Name, v, approve)
	if id <= 0 {
		t.Fatal("missing approved plan ID")
	}
}

func runScheduledPilot(t *testing.T, ctx context.Context, rt *databaseRuntime) {
	t.Helper()
	db := rt.spec.Name
	store := trigger.NewStore(rt.spec.Pool)
	trigger.Default.Register(db, store, rt.cfg.Review.LargeTableBytes)
	defer trigger.Default.Unregister(db, store)
	now := time.Now()
	for range 2 {
		if err := trigger.Default.PreUpgrade(ctx, db, 18, "pg_upgrade", now); err != nil {
			t.Fatal(err)
		}
	}
	scheduler := rt.reviewScheduler(store)
	scheduler.Sources = nil
	for range 2 {
		if _, err := scheduler.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	err := rt.spec.Pool.QueryRow(ctx, `SELECT count(*) FROM sage.review_investigation
 WHERE database_name=$1`, db).Scan(&n)
	if err != nil || n != 1 {
		t.Fatalf("duplicate triggers created %d investigations: %v", n, err)
	}
}

func attachReviewProvider(t *testing.T, rt *databaseRuntime) *atomic.Int32 {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		name, args := "submit_review", `{"ranking":[],"hypotheses":[],"report":[]}`
		if n == 1 {
			name, args = "read_review_history", `{"hours":2}`
		}
		fn := map[string]string{"name": name, "arguments": args}
		call := map[string]any{"id": fmt.Sprint(n), "type": "function", "function": fn}
		msg := map[string]any{"role": "assistant", "tool_calls": []any{call}}
		choice := map[string]any{"message": msg, "finish_reason": "tool_calls"}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{choice}, "usage": map[string]int{"total_tokens": 50},
		}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	cfg := config.LLMConfig{Enabled: true, Endpoint: srv.URL, Model: "local-review",
		APIKey: randomSuffix(t), TimeoutSeconds: 30, TokenBudgetDaily: 100000}
	rt.llmManager = llm.NewManager(nil, nil, false).WithReview(llm.New(&cfg,
		func(string, string, ...any) {}))
	return &hits
}

func pilotApproval(t *testing.T, rt *databaseRuntime, v *coordinator.View) func(changeplan.Plan) {
	t.Helper()
	pool, db := rt.spec.Pool, rt.spec.Name
	mgr := fleet.NewManager(rt.cfg)
	mgr.RegisterInstance(&fleet.DatabaseInstance{
		Name: db, Pool: pool, Status: &fleet.InstanceStatus{},
		ReviewPilotEnabled: rt.reviewPilotEnabled(),
	})
	deps := &api.RuntimeDeps{ConfigController: config.NewConfigController(rt.cfg, nil)}
	router, err := api.NewRouterFullRuntime(mgr, rt.cfg, pool, nil, nil, rt.llmManager, deps,
		api.SessionAuthMiddleware(pool))
	if err != nil {
		t.Fatal(err)
	}
	id := overrideAuthor(t, pool)
	return func(p changeplan.Plan) {
		path := fmt.Sprintf("/api/v1/plans/%d/approve?database=%s", p.ID, url.QueryEscape(db))
		send := func(hash string) *httptest.ResponseRecorder {
			return adminAPIRequest(t, router, pool, id, http.MethodPost, path,
				map[string]string{"plan_hash": hash, "mode": "all"})
		}
		if stale := send(v.Discovery.Pilot.Revision); stale.Code != http.StatusConflict {
			t.Fatalf("wrong approval digest returned HTTP %d", stale.Code)
		}
		ok := send(p.PlanHash)
		var body struct {
			OK       bool   `json:"ok"`
			Status   string `json:"status"`
			Database string `json:"database"`
			PlanID   int64  `json:"plan_id"`
		}
		if ok.Code != 200 || json.Unmarshal(ok.Body.Bytes(), &body) != nil || !body.OK ||
			body.Status != "approved" || body.Database != db || body.PlanID != p.ID {
			t.Fatalf("approval returned HTTP %d and %+v", ok.Code, body)
		}
	}
}
