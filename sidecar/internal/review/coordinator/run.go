package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/pg-sage/sidecar/internal/budget"
	"github.com/pg-sage/sidecar/internal/catalogread"
	"github.com/pg-sage/sidecar/internal/evidence/workpack"
	"github.com/pg-sage/sidecar/internal/histstore"
	"github.com/pg-sage/sidecar/internal/review/candidate"
	"github.com/pg-sage/sidecar/internal/review/gen/autovacuum"
	"github.com/pg-sage/sidecar/internal/review/gen/capacity"
	reviewconfig "github.com/pg-sage/sidecar/internal/review/gen/config"
	"github.com/pg-sage/sidecar/internal/review/gen/connections"
	"github.com/pg-sage/sidecar/internal/review/gen/indexes"
	"github.com/pg-sage/sidecar/internal/review/gen/planstability"
	"github.com/pg-sage/sidecar/internal/review/gen/schemadebt"

	"github.com/pg-sage/sidecar/internal/review/rubric"
)

// Limit concurrent provider and database reads across the process. A
// waiting database has no active lease. An episode releases its slot
// before the next observation so other databases can make progress.
var reviewSlots = make(chan struct{}, 2)

func (c *Coordinator) bounded(ctx context.Context, id int64, grade *rubric.Grade) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case reviewSlots <- struct{}{}:
		defer func() { <-reviewSlots }()
	}
	ep, err := c.claim(ctx, id)
	if ep == nil || err != nil {
		return err
	}
	if ep.Revision > 1 {
		if err = ep.recoverExperiment(ctx); err != nil {
			return err
		}
	}
	ep.Phase = "grade"
	if grade == nil {
		grade, err = rubric.NewStore(c.Pool).GradeByID(ctx, c.Database, ep.RunID)
		if err != nil {
			return ep.fail(ctx, fmt.Errorf("reload grade for review %d: %w", ep.RunID, err))
		}
	}
	ep.Grade = grade
	if ep.Revision == 1 {
		if err = ep.stage(ctx, time.Now(), "grade", "done", "rubric recorded", ep.RunID); err != nil {
			return ep.fail(ctx, err)
		}
	}
	return ep.execute(ctx)
}

// Run follows the existing rubric and trigger claims. No entry point takes
// a caller-supplied database or SQL. Only finished reviews may be claimed.
func (c *Coordinator) Run(ctx context.Context, out rubric.Outcome) error {
	if out.RunID <= 0 {
		return errors.New("missing graded review")
	}
	return c.bounded(ctx, out.RunID, &out.Grade)
}

func (c *Coordinator) Resume(ctx context.Context) error {
	if c != nil && c.Config != nil && (!c.Config.Review.DeepReview.Enabled ||
		!c.Config.Review.Enabled) {
		_, err := c.claim(ctx, 0)
		return err
	}
	if err := c.bounded(ctx, 0, nil); err != nil || !c.Config.Review.ProposalsAllowed() {
		return err
	}
	// A leader that starts after conclusion must resolve the same pinned route
	// used by claim. The runtime coordinator still carries unselected clients,
	// and a run may have concluded on either configured route.
	for _, d := range routes(c.Model) {
		current := *c
		current.Model = d
		if err := current.settleProposal(ctx, 0); err != nil {
			return err
		}
	}
	return nil
}

func (e *episode) execute(parent context.Context) error {
	d := e.Config.Review.DeepReview
	owned, lost := context.WithCancelCause(parent)
	defer lost(nil)
	ctx, cancel := context.WithTimeout(owned, time.Duration(d.MaxSeconds)*time.Second)
	defer cancel()
	stop := make(chan struct{})
	go e.watch(ctx, lost, stop)
	defer close(stop)
	if e.ClaimedModel != e.Model.ModelName || e.Prompt != e.contract() ||
		e.Profile != d.HistoryProfile {
		e.Phase = "policy"
		return e.settle(ctx, "inconclusive", "model, prompt or profile changed since the claim",
			stageStop{code: "policy_changed"})
	}
	state, why, err := e.investigate(ctx)
	cleanup, release := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
	defer release()
	if errors.Is(err, ErrBudget) {
		return e.settle(cleanup, "inconclusive", ErrBudget.Error(), stageStop{code: "budget"})
	}
	if errors.Is(err, errModelInterrupted) {
		return e.settle(cleanup, "inconclusive", err.Error(),
			stageStop{code: "model_pass_interrupted"})
	}
	if err != nil {
		// owned ends only when the leader stops or the claim is lost or unconfirmed.
		return e.fail(owned, err)
	}
	return e.conclude(cleanup, state, why)
}

// A poll error says nothing about the claim. Tolerate a few in a row before
// giving up on an owner that can no longer confirm its lease.
const watchErrors = 3

var errOwnerUnknown = errors.New("review owner could not confirm its claim")

// Cancel active read contexts when ownership is lost, including API cancellation.
func (e *episode) watch(ctx context.Context, cancel context.CancelCauseFunc,
	stop <-chan struct{}) {
	watchOwner(ctx, cancel, stop, time.Second, e.owned)
}

func (e *episode) owned(ctx context.Context) (bool, error) {
	err := e.checkOwner(ctx)
	if errors.Is(err, ErrFence) {
		return false, nil
	}
	return err == nil, err
}

func watchOwner(ctx context.Context, cancel context.CancelCauseFunc, stop <-chan struct{},
	every time.Duration, owned func(context.Context) (bool, error)) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	failed := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-stop:
			return
		case <-ticker.C:
		}
		ok, err := owned(ctx)
		switch {
		case err != nil && ctx.Err() != nil:
			return
		case err != nil:
			if failed++; failed >= watchErrors {
				cancel(fmt.Errorf("%w: %w", errOwnerUnknown, err))
				return
			}
		case !ok:
			cancel(ErrFence)
			return
		default:
			failed = 0
		}
	}
}

func (e *episode) investigate(ctx context.Context) (string, string, error) {
	e.Phase = "model review"
	if err := e.interruptedModelPass(ctx); err != nil {
		return "", "", err
	}
	if locked, err := e.lockRequest(ctx); err != nil {
		return "", "", err
	} else if locked != nil {
		return e.recheckLock(ctx, locked)
	}
	e.Phase = "discovery"
	waiting, err := e.discover(ctx)
	if err != nil {
		return "", "", err
	}
	if e.Pack == "" || string(e.Report) == "{}" {
		e.Phase = "evidence pack"
		if err = e.analyze(ctx); err != nil {
			return "", "", err
		}
	} else if !waiting && e.needsDecisionPack() {
		e.Phase = "updated decision evidence"
		if err = e.refreshPilot(ctx); err != nil {
			return "", "", err
		}
	}
	if waiting {
		if e.Calls == 0 {
			e.Phase = "observation"
			return "", "", ErrBudget
		}
		return "waiting_observation", "waiting for consecutive hourly query measurements", nil
	}
	if !e.Config.Review.DeepReview.DiscoveryEnabled {
		return "inconclusive", "discovery disabled, deterministic report available", nil
	}
	if e.Discovery.Ratio >= 2 {
		return "concluded", "mean duration doubled or more, check workload mix and plans", nil
	}
	return "concluded", "no twofold regression in the measured pairs", nil
}

func (e *episode) analyze(ctx context.Context) error {
	end := time.Now().UTC().Truncate(time.Hour)
	if e.Discovery.To != nil {
		end = e.Discovery.To.UTC()
	}
	p, err := e.capturePack(ctx, end)
	if err != nil {
		return err
	}
	all, err := e.generate(ctx, p)
	if err != nil {
		return err
	}
	return e.assess(ctx, p, all)
}

func (e *episode) capturePack(ctx context.Context, end time.Time) (*workpack.Pack, error) {
	start := time.Now()
	if err := e.reserve(ctx, 1, 0); err != nil {
		return nil, err
	}
	cfg := e.Config
	req := workpack.Request{Database: e.Database, Window: workpack.Window{
		From: end.AddDate(0, 0, -cfg.Review.WindowDays), To: end}, Location: time.UTC, Now: start,
		PGVersion: e.Version, Platform: e.Platform, Timeouts: catalogread.FromSafety(cfg.Safety),
		HourlyDays: cfg.Retention.QueryRollupHourlyDays}
	p, err := workpack.Build(ctx, e.Pool, req)
	if err != nil {
		return nil, fmt.Errorf("review pack: %w", err)
	}
	if err = e.savePack(ctx, p, start); err != nil {
		return nil, err
	}
	if e.Pack != "" && string(e.Report) != "{}" {
		return p, e.bindRefresh(ctx, p, start)
	}
	if err = e.bindPack(ctx, p.ContentSHA256, req.Window.From, req.Window.To); err != nil {
		return nil, err
	}
	if err = e.stage(ctx, start, "pack", "done", "", p.Manifest.Completeness); err != nil {
		return nil, err
	}
	return p, nil
}

func (e *episode) generators() []candidate.Generator {
	t := catalogread.FromSafety(e.Config.Safety)
	catalog := catalogread.New(e.Pool, t)
	proof := e.measurements()
	return []candidate.Generator{
		indexes.New(proof.indexes), autovacuum.New(), reviewconfig.New(),
		capacity.New(capacity.Config{Calls: capacity.NewDBCallSource(e.Pool), Log: proof.forecasts}),
		planstability.New(planstability.NewDBSource(catalog)),
		connections.New(connections.NewDBSource(histstore.Resolve(e.Pool),
			budget.NewCatalog(e.Pool, t))),
		schemadebt.New(schemadebt.NewDBSource(e.Pool, catalog), schemadebt.Options{
			LargeTableBytes: e.Config.Review.LargeTableBytes}),
	}
}

func (e *episode) generate(ctx context.Context, p *workpack.Pack) ([]candidate.Candidate, error) {
	return e.runGenerators(ctx, p, e.generators())
}

func (e *episode) runGenerators(ctx context.Context, p *workpack.Pack,
	generators []candidate.Generator) ([]candidate.Candidate, error) {
	opt := e.Config.LLM.Optimizer
	env := candidate.Env{Database: e.Database, WindowDays: e.Config.Review.WindowDays,
		MinImprovementPct: opt.HypoPGMinImprovePct, MaxIndexesPerTable: opt.MaxIndexesPerTable}
	var all []candidate.Candidate
	var missing error
	completed := 0
	stateOfSet := "done"
	for _, g := range generators {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		start := time.Now()
		e.Phase = g.Name()
		if err := e.reserve(ctx, 1, 0); err != nil {
			return nil, err
		}
		items, coverage, err := g.Generate(ctx, p, env)
		if err != nil {
			recordErr := e.stage(ctx, start, g.Name(), "failed", "generator unavailable",
				failureOutput(err, nil))
			missing = errors.Join(missing, fmt.Errorf("%s: %w", g.Name(), err))
			if recordErr != nil || ctx.Err() != nil {
				return nil, errors.Join(missing, recordErr, ctx.Err())
			}
			stateOfSet = "partial"
			continue
		}
		completed++
		state := "done"
		if coverage.Status == candidate.CoveragePartial {
			state = "partial"
		}
		if err = e.stage(ctx, start, g.Name(), state, strconv.Itoa(len(items))+" candidates",
			coverage); err != nil {
			return nil, err
		}
		all = append(all, items...)
	}
	if completed == 0 {
		return nil, errors.Join(errors.New("no review check completed"), missing)
	}
	e.Phase = "candidate storage"
	start := time.Now()
	if _, err := candidate.NewStore(e.Pool).Save(ctx, e.RunID, all); err != nil {
		return nil, err
	}
	return all, e.stage(ctx, start, "candidates", stateOfSet, "persisted", len(all))
}

func (e *episode) setReport(analysis, decision any) error {
	b, err := json.Marshal(map[string]any{"analysis": analysis, "decision": decision})
	if err == nil {
		e.Report = b
	}
	return err
}
