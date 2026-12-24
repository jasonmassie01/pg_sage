package coordinator

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/review/modelpass"
)

// Simulate restart after persisting a proposal request and before the
// application has submitted it. Both attempts share a real proposal store.
func TestReviewRecoverProposalWithSameSelectedProvider(t *testing.T) {
	c, id := pilotDatabase(t)
	ctx := t.Context()
	cfg := config.LLMConfig{Enabled: true, Endpoint: "https://one.invalid", Model: "alias"}
	client := llm.New(&cfg, func(string, string, ...any) {})
	c.Config.Review.DeepReview.ProposalsEnabled = true
	c.Config.Review.ModelPass = config.ReviewModelPassOff
	c.Model = modelpass.Deps{Model: client, ModelName: cfg.Model}
	// The production handoff creates the grade receipt before the first lease.
	if err := pgx.BeginFunc(ctx, c.Pool, func(tx pgx.Tx) error {
		return c.Enqueue(ctx, tx, id)
	}); err != nil {
		t.Fatal(err)
	}
	e, err := c.claim(ctx, id)
	if err != nil || e == nil {
		t.Fatalf("first claim %v", err)
	}
	state, why, err := e.investigate(ctx)
	if err != nil || state != "concluded" || e.Discovery.Pilot == nil ||
		e.Discovery.Pilot.Proposal == nil {
		t.Fatalf("missing pilot %s %v", state, err)
	}
	if err = e.stage(ctx, time.Now(), "proposal_request", "done", "submit for human review",
		e.Discovery.Pilot.Revision); err != nil {
		t.Fatal(err)
	}
	if err = e.finish(ctx, state, why); err != nil {
		t.Fatal(err)
	}
	c.Owner = "next"
	changeReviewSettings(c, "provider", cfg, client)
	assertRecoveryPlan(t, c, id, false)
	client.Reconfigure(&cfg)
	for _, target := range []string{"changed", "sage-review/v1"} {
		_, err := c.Pool.Exec(ctx, `UPDATE sage.review_investigation SET actor=$2 WHERE run_id=$1`,
			id, target)
		if err != nil {
			t.Fatal(err)
		}
		assertRecoveryPlan(t, c, id, target == "sage-review/v1")
	}
	assertRecoveryPlan(t, c, id, true)
}

func assertRecoveryPlan(t *testing.T, c *Coordinator, id int64, want bool) {
	t.Helper()
	ctx := t.Context()
	if err := c.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	v, err := ByID(ctx, c.Pool, c.Database, id)
	if err != nil || v == nil || (v.Plan != nil) != want || v.State != "concluded" {
		t.Fatalf("want pending=%v: plan missing, mismatched or out of scope: %v", want, err)
	}
	var plans, actions int
	err = c.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM sage.plan),
  (SELECT count(*) FROM sage.action_log)`).Scan(&plans, &actions)
	if err != nil || (plans == 1) != want || plans > 1 || actions != 0 {
		t.Fatalf("plan count=%d actions=%d err=%v", plans, actions, err)
	}
}
