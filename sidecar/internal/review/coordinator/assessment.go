package coordinator

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/evidence/workpack"
	"github.com/pg-sage/sidecar/internal/review/candidate"
	"github.com/pg-sage/sidecar/internal/review/modelpass"
	"github.com/pg-sage/sidecar/internal/review/plan"
	"github.com/pg-sage/sidecar/internal/review/report"
)

// Reserve across all samples. On a crash we keep the reservation spent,
// rather than replaying a model call that may have incurred a charge.
func (e *episode) assess(ctx context.Context, p *workpack.Pack, all []candidate.Candidate) error {
	start := time.Now()
	if err := e.diagnose(ctx, p); err != nil {
		return err
	}
	e.Phase = "model review"
	s := modelpass.SettingsFrom(e.Config.Review)
	d := e.Model
	var model *workpack.Pack
	var err error
	discovery := len(all) == 0 && e.Config.Review.DeepReview.DiscoveryEnabled
	if (len(all) > 0 || discovery) && s.Mode != config.ReviewModelPassOff && d.Model != nil {
		if e.Config.Review.DeepReview.DiscoveryEnabled {
			d.ReadHistory = e.historyTool()
			d.ReadProbe = e.probeTool()
		}
		model, err = workpack.ForModel(p, workpack.ModelOptions{
			HashIdentifiers: e.Config.Review.HashIdentifiers, PseudonymKey: e.PseudonymKey})
		if err != nil {
			return err
		}
		if err = e.reserveModel(ctx, s.Runs, &d); err != nil {
			return err
		}
	}
	d.RecordTrace = func(ctx context.Context, r modelpass.Trace) error {
		return e.stage(ctx, start, fmt.Sprintf("model_request_%d", r.Attempt),
			"done", "request digests recorded", r)
	}
	rep, err := modelpass.Review(ctx, s, d, modelpass.Input{RunID: e.RunID, Database: e.Database,
		Pack: model, Candidates: all, Grade: e.Grade, Discovery: discovery})
	if err != nil {
		return err
	}
	if err = e.modelStage(ctx, start, rep); err != nil {
		return err
	}
	e.Phase = "experiment"
	if err = e.experiment(ctx, all); err != nil {
		return err
	}
	e.Phase = "decision"
	return e.decide(ctx, p, model, all, rep)
}

func (e *episode) reserveModel(ctx context.Context, runs int, d *modelpass.Deps) error {
	if runs < 1 || runs > 5 || runs%2 == 0 {
		return modelpass.ErrInvalidSettings
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	cfg := e.Config.Review.DeepReview
	b := modelpass.BudgetFor(e.Config.LLM.ReviewLLM.MaxOutputTokens)
	b.MaxSteps = min(b.MaxSteps, cfg.MaxSteps/runs)
	b.MaxTokens = min(b.MaxTokens, e.Tokens/runs)
	b.StepTokens = min(b.StepTokens, b.MaxTokens)
	b.MaxCalls = min(b.MaxCalls, max(0, e.Calls-4)/runs)
	deadline, wall := e.sampleWindow(ctx, runs, d.Parallel)
	b.Wall = min(b.Wall, wall)
	if b.MaxTokens == 0 || b.MaxSteps == 0 || b.Wall <= 0 {
		return ErrBudget
	}
	if err := e.holdModel(ctx, b.MaxSteps*runs, b.MaxCalls*runs, b.MaxTokens*runs); err != nil {
		return err
	}
	d.Budget, d.SampleDeadline = b, deadline
	return nil
}

// Share the time left after discovery across serial batches. Keep up to five
// seconds for recording, fallback and decision writes, or a fifth of a short
// episode. The absolute cutoff also accounts for booking and admission delays.
func (e *episode) sampleWindow(ctx context.Context, runs, parallel int) (time.Time, time.Duration) {
	now := time.Now()
	left := time.Duration(e.Config.Review.DeepReview.MaxSeconds) * time.Second
	if deadline, ok := ctx.Deadline(); ok {
		left = min(left, deadline.Sub(now))
	}
	if left <= 0 {
		return now, 0
	}
	batches := 1
	if runs > 1 && e.Config.Review.Consensus == config.ReviewConsensusRefute {
		batches = 2
	} else if parallel > 0 {
		batches += (runs - 1) / parallel
	}
	available := left - min(5*time.Second, left/5)
	return now.Add(available), available / time.Duration(batches)
}

// There is one pass per investigation. Hold all samples and their steps
// atomically, even when the token ceiling is larger than a full model pass.
// A restart may resume observation, never repeat a possibly billed pass.
func (e *episode) holdModel(ctx context.Context, steps, calls, tokens int) error {
	err := e.Pool.QueryRow(ctx, `/* pg_sage */ WITH booked AS (
 UPDATE sage.review_investigation SET remaining_calls=remaining_calls-$5,
  remaining_tokens=remaining_tokens-$6,updated_at=now()
 WHERE `+owns+` AND remaining_calls>=$5 AND remaining_tokens>=$6
 AND NOT EXISTS (SELECT 1 FROM sage.review_stage_run
  WHERE run_id=$1 AND stage='model_reservation')
 RETURNING run_id,remaining_calls,remaining_tokens
 ), receipt AS (
 INSERT INTO sage.review_stage_run(run_id,stage,attempt,owner,state,reason,output,started_at)
 SELECT run_id,'model_reservation',$3,$2,'done','reserved before sampling',
  jsonb_build_object('steps',$7::int,'calls',$5::int,'tokens',$6::int),now()
 FROM booked RETURNING run_id)
 SELECT remaining_calls,remaining_tokens FROM booked JOIN receipt USING (run_id)`,
		e.RunID, e.Owner, e.Revision, e.Database, calls, tokens, steps).Scan(&e.Calls, &e.Tokens)
	if errors.Is(err, pgx.ErrNoRows) {
		if err = e.checkOwner(ctx); err != nil {
			return err
		}
		return ErrBudget
	}
	return err
}

var errModelInterrupted = errors.New(
	"the model pass was interrupted after its reservation, a second pass is not charged")

// A resumed run whose reserved model pass never reached a decision cannot
// finish its report. End it before any read rather than rebuild the pack and
// candidates only for holdModel to refuse the second pass.
func (e *episode) interruptedModelPass(ctx context.Context) error {
	if e.Revision < 2 || string(e.Report) != "{}" {
		return nil
	}
	var held bool
	err := e.Pool.QueryRow(ctx, `/* pg_sage */ SELECT EXISTS(SELECT FROM sage.review_stage_run
 WHERE run_id=$1 AND stage='model_reservation')`, e.RunID).Scan(&held)
	if err != nil {
		return fmt.Errorf("read model reservation of review %d: %w", e.RunID, err)
	}
	if held {
		return errModelInterrupted
	}
	return nil
}

// Model and compiler advice cannot enter the separate, deterministic index pilot.
func (e *episode) decide(ctx context.Context, p, model *workpack.Pack,
	all []candidate.Candidate, rep report.Report) error {
	start := time.Now()
	in := plan.Input{Ladder: e.measurements().ladder, RunID: e.RunID, Database: e.Database, Pack: p, Report: rep, Candidates: all,
		Model: e.Model.ModelName, MinImprovementPct: e.Config.LLM.Optimizer.HypoPGMinImprovePct}
	if model != nil {
		in.Pseudonyms = model.Pseudonyms
	}
	res, err := plan.Build(ctx, in)
	if err != nil {
		return err
	}
	for _, s := range res.Steps {
		res.Advice = append(res.Advice, plan.Advice{Origin: s.Origin, OriginRef: s.OriginRef,
			Kind: s.Kind, Target: s.Target, Title: s.Title, EvidenceIDs: s.EvidenceIDs,
			Reason: plan.ReasonAdviceOnly, Detail: "Outside the single-index pilot"})
	}
	res.Plan = nil
	res.Steps = []plan.Step{}
	res.Message = plan.NoChangesProposed
	if e.Config.Review.ProposalsAllowed() {
		res.Message = "See the query regression decision for any separate index change."
	} else if len(res.Advice) > 0 {
		res.Message = "These recommendations are advisory."
	}
	if err = e.reserve(ctx, 0, 0); err != nil {
		return err
	}
	if _, err = plan.NewStore(e.Pool, nil, nil).Save(ctx, res); err != nil {
		return err
	}
	if err = e.setReport(rep, res); err != nil {
		return err
	}
	return e.stage(ctx, start, "decision", "done", res.Message, len(res.Advice))
}
