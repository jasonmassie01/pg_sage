package coordinator

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/review/modelpass"
)

func TestModelReservationCannotRestartItsStepBudget(t *testing.T) {
	c, id := fixture(t)
	ctx := context.Background()
	d := &c.Config.Review.DeepReview
	d.MaxSteps, d.MaxToolCalls, d.MaxTokens = 5, 80, 600000
	ep, err := c.claim(ctx, id)
	if err != nil || ep == nil {
		t.Fatalf("first claim: %+v %v", ep, err)
	}
	var deps modelpass.Deps
	if err = ep.reserveModel(ctx, 1, &deps); err != nil || deps.Budget.MaxSteps != 5 ||
		ep.Calls != 68 || ep.Tokens != 450000 {
		t.Fatalf("first reservation: %+v %v", ep, err)
	}
	if _, err = c.Pool.Exec(ctx, `UPDATE sage.review_investigation SET lease_until=now()
 WHERE run_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	c.Owner = "second-leader"
	next, err := c.claim(ctx, 0)
	if err != nil || next == nil || next.Revision <= ep.Revision {
		t.Fatalf("new claim: %+v %v", next, err)
	}
	if err = ep.reserveModel(ctx, 1, &deps); !errors.Is(err, ErrFence) {
		t.Fatalf("stale owner %v", err)
	}
	if err = next.reserveModel(ctx, 1, &deps); !errors.Is(err, ErrBudget) ||
		next.Calls != ep.Calls || next.Tokens != ep.Tokens {
		t.Fatalf("step budget reset: %+v %v", next, err)
	}
	var steps, calls, tokens int
	err = c.Pool.QueryRow(ctx, `SELECT (output->>'steps')::int,(output->>'calls')::int,
 (output->>'tokens')::int FROM sage.review_stage_run
 WHERE run_id=$1 AND stage='model_reservation' AND attempt=$2 AND state='done'`,
		id, ep.Revision).Scan(&steps, &calls, &tokens)
	if err != nil || steps != 5 || calls != 12 || tokens != 150000 {
		t.Fatalf("model hold steps=%d calls=%d tokens=%d err=%v", steps, calls, tokens, err)
	}
}

func TestModelBudgetRejectsInvalidSamples(t *testing.T) {
	ep := &episode{Coordinator: &Coordinator{Config: config.DefaultConfig()}, Tokens: 10000, Calls: 12}
	for _, runs := range []int{-1, 0, 2, 6} {
		d := modelpass.Deps{}
		err := ep.reserveModel(context.Background(), runs, &d)
		if !errors.Is(err, modelpass.ErrInvalidSettings) || d.Budget.MaxSteps != 0 ||
			ep.Calls != 12 || ep.Tokens != 10000 {
			t.Fatalf("invalid sample count %d: %+v %v", runs, ep, err)
		}
	}
}

func TestSameAliasReviewResumeRequiresSameProviderAndSettings(t *testing.T) {
	for _, change := range []string{"provider", "runs", "mode", "cap", "consensus"} {
		t.Run(change, func(t *testing.T) {
			c, id := fixture(t)
			cfg := config.LLMConfig{Enabled: true, Model: "shared-alias", Endpoint: "https://one.invalid",
				APIKey: t.Name()}
			client := llm.New(&cfg, func(string, string, ...any) {})
			c.Model = modelpass.Deps{Model: client, ModelName: cfg.Model}
			ctx := context.Background()
			first, err := c.claim(ctx, id)
			if err != nil || first == nil {
				t.Fatalf("first claim %+v %v", first, err)
			}
			if err = first.finish(ctx, "waiting_observation", "history"); err != nil {
				t.Fatal(err)
			}
			changeReviewSettings(c, change, cfg, client)
			if err = Control(ctx, c.Pool, c.Database, id, "resume"); err != nil {
				t.Fatal(err)
			}
			if err = c.Resume(ctx); err != nil {
				t.Fatal(err)
			}
			v, err := Latest(ctx, c.Pool, c.Database)
			if err != nil || v == nil || v.State != "inconclusive" ||
				!strings.Contains(v.Reason, "changed") ||
				v.RemainingCalls != first.Calls || v.RemainingTokens != first.Tokens {
				t.Fatalf("changed settings proceeded %+v %v", v, err)
			}
		})
	}
}

func changeReviewSettings(c *Coordinator, change string, cfg config.LLMConfig, client *llm.Client) {
	r := &c.Config.Review
	switch change {
	case "provider":
		next := cfg
		next.Endpoint = "https://two.invalid"
		client.Reconfigure(&next)
	case "runs":
		if r.ModelRuns == 1 {
			r.ModelRuns = 3
		} else {
			r.ModelRuns = 1
		}
	case "mode":
		if r.ModelPass == config.ReviewModelPassOff {
			r.ModelPass = config.ReviewModelPassOn
		} else {
			r.ModelPass = config.ReviewModelPassOff
		}
	case "cap":
		c.Config.LLM.ReviewLLM.MaxOutputTokens++
	case "consensus":
		if r.Consensus == config.ReviewConsensusRefute {
			r.Consensus = config.ReviewConsensusMajority
		} else {
			r.Consensus = config.ReviewConsensusRefute
		}
	}
}
