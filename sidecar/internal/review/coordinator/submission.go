package coordinator

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/review/bridge"
	"github.com/pg-sage/sidecar/internal/review/modelpass"
)

// A policy expansion cannot grant a paused investigation more authority.
func (c *Coordinator) contract() string {
	cfg := c.Config.Review
	d := cfg.DeepReview
	route := c.Config.LLM.ReviewLLM
	policy := fmt.Sprintf("%q", []string{
		modelpass.DiscoveryVersion, modelpass.ToolPolicy, c.Model.ProviderHash,
		d.LiveProfile, cfg.ModelPass, cfg.Consensus, string(c.Model.Protocol),
		fmt.Sprint(cfg.ModelRuns, d.MaxSteps, route.MaxOutputTokens, route.FallbackToGeneral),
		fmt.Sprint(d.DiscoveryEnabled, d.CloneExperiments, cfg.ProposalsAllowed(), cfg.HashIdentifiers),
	})
	return fmt.Sprintf("%s/%x", modelpass.PromptVersion, sha256.Sum256([]byte(policy)))
}

// routes are the configured model routes, the primary and any fallback,
// each resolved alone. Which one is usable now is transient.
func routes(d modelpass.Deps) []modelpass.Deps {
	primary := d
	primary.Fallback, primary.FallbackName = nil, ""
	out := []modelpass.Deps{primary.SelectModel()}
	if d.Fallback != nil {
		fallback := primary
		fallback.Model, fallback.ModelName, fallback.ProviderHash = d.Fallback, d.FallbackName, ""
		out = append(out, fallback.SelectModel())
	}
	return out
}

// pinRoute keeps the configured route a claim recorded. An open breaker or
// a spent daily budget changes only which route is usable now, never the
// claim. A route no longer configured or since disabled keeps the current
// choice, so the claim still ends policy_changed.
func (c *Coordinator) pinRoute(configured modelpass.Deps, model, prompt string) {
	for _, d := range routes(configured) {
		if m, ok := d.Model.(interface{ IsEnabled() bool }); ok && !m.IsEnabled() {
			continue
		}
		pinned := *c
		pinned.Model = d
		if d.ModelName == model && pinned.contract() == prompt {
			c.Model = d
			return
		}
	}
}

func (e *episode) conclude(ctx context.Context, state, why string) error {
	if state == "concluded" {
		if queued, err := e.waitForLock(ctx); err != nil || queued {
			return err
		}
	}
	p := e.Discovery.Pilot
	submit := state == "concluded" && p != nil && p.Proposal != nil &&
		e.Config.Review.ProposalsAllowed()
	if !submit && state != "waiting_observation" {
		reason := noIndexProposal
		if !e.Config.Review.ProposalsAllowed() {
			reason = proposalsOff
		}
		if err := e.stage(ctx, time.Now(), "proposal", "skipped", reason, nil); err != nil {
			return err
		}
	}
	if submit {
		if err := e.stage(ctx, time.Now(), "proposal_request", "done",
			"validate the index for human review", p.Revision); err != nil {
			return err
		}
	}
	if err := e.finish(ctx, state, why); err != nil || !submit {
		return err
	}
	return e.settleProposal(ctx, e.RunID)
}

// Recovery can finish only the original request for the exact final attempt.
// ProposeReview serializes duplicate delivery under the scoped decision lock.
func (c *Coordinator) settleProposal(ctx context.Context, id int64) error {
	var run, revision int64
	var status string
	err := c.Pool.QueryRow(ctx, `/* pg_sage */ SELECT i.run_id,i.revision,r.status
 FROM sage.review_investigation i JOIN sage.review_run r ON r.id=i.run_id
 JOIN sage.review_stage_run s ON s.run_id=i.run_id AND s.stage='proposal_request'
 AND s.attempt=i.revision AND s.owner=i.owner AND s.state='done'
 AND s.output=i.discovery->'pilot'->'revision'
 WHERE i.database_name=$1 AND i.state='concluded' AND i.prompt=$2 AND i.model=$4
 AND `+targetBinding+`
 AND ($5::bigint=0 OR i.run_id=$5) AND i.deadline>now()
 AND NOT EXISTS(SELECT FROM sage.review_stage_run t
  WHERE t.run_id=i.run_id AND t.stage='proposal')
 ORDER BY i.run_id DESC LIMIT 1`, c.Database, c.contract(), c.historyID(),
		c.Model.ModelName, id).Scan(&run, &revision, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	start := time.Now()
	state, reason := "skipped", "partial rubric evidence, rerun after producers recover"
	var link *bridge.Link
	if status == "done" {
		link, err = bridge.Propose(ctx, c.Pool, c.Database, run, c.Config.Review.ProposalsAllowed())
		state, reason = "partial", "index plan unavailable, refresh the evidence and check for conflicts"
		if link != nil {
			state, reason = "done", "index plan submitted for human review"
		}
	}
	state, reason, output := proposalReceipt(state, reason, link, err)
	doc, marshalErr := json.Marshal(output)
	if marshalErr != nil {
		return errors.Join(err, marshalErr)
	}
	_, writeErr := c.Pool.Exec(ctx, `/* pg_sage */ INSERT INTO sage.review_stage_run
 (run_id,stage,attempt,owner,state,reason,output,started_at)
 SELECT run_id,'proposal',revision,owner,$4,$5,$6,$7 FROM sage.review_investigation
 WHERE run_id=$1 AND database_name=$2 AND revision=$3 AND state='concluded'
 ON CONFLICT DO NOTHING`, run, c.Database, revision, state, reason, string(doc), start)
	return errors.Join(err, writeErr)
}

func proposalReceipt(state, reason string, link *bridge.Link, err error) (string, string, any) {
	var ref int64
	if link != nil {
		ref = link.PlanID
	}
	output := stageOutput(state, reason, ref)
	if err != nil && link == nil {
		state, reason = "failed", "index plan unavailable, refresh the evidence and check for conflicts"
		output = failureOutput(err, nil)
	}
	return state, reason, output
}
