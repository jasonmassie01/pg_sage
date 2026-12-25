package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/histstore"
	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/metricsreg"
	"github.com/pg-sage/sidecar/internal/review/coordinator"
	"github.com/pg-sage/sidecar/internal/review/modelpass"
	"github.com/pg-sage/sidecar/internal/review/rubric"
	"github.com/pg-sage/sidecar/internal/review/trigger"
)

// Sage Review's triggers (review-04a): wiring. Each database runtime with
// review.enabled registers its trigger queue (sage.review_trigger) with
// trigger.Default for the request hooks, polls the stored sources, and on
// the leader starts a review run (kind review) for the triggers that are
// due. A run lists its trigger kinds in sage.review_run.triggers, and
// each trigger row names the run that consumed it ("why now").

// The loop's timing; tests shorten them.
var (
	reviewTriggerFirst = 2 * time.Minute
	reviewTriggerTick  = 5 * time.Minute
)

const (
	// reviewTriggerSourceEvery spaces the polls of the stored sources.
	reviewTriggerSourceEvery = time.Hour
	// reviewTriggerLease outlives the reaper's stale-run bound, so a
	// claim is never reclaimed while its run may still be running.
	reviewTriggerLease = rubric.StaleRunAfter + 5*time.Minute
)

// startReviewTriggers starts the trigger loop.
func (rt *databaseRuntime) startReviewTriggers() {
	if !rt.cfg.Review.Enabled || !rt.cfg.Review.DeepReview.Enabled {
		rt.start(rt.settleDisabledReviews)
	}
	if !rt.cfg.Review.Enabled {
		return
	}
	store := trigger.NewStore(rt.spec.Pool)
	sched := rt.reviewScheduler(store)
	trigger.Default.Register(rt.spec.Name, store, rt.cfg.Review.LargeTableBytes)
	rt.start(func() {
		defer trigger.Default.Unregister(rt.spec.Name, store)
		everyAfter(rt.ctx, reviewTriggerFirst, reviewTriggerTick, func(ctx context.Context) {
			if !currentFleetLeader().IsLeader() {
				return
			}
			// Resume settles pending investigations while Deep Review is off.
			if err := rt.deepCoordinator().Resume(ctx); err != nil && ctx.Err() == nil {
				logWarn(rt.spec.Scope, "db %q: resume review: %v", rt.spec.Name, err)
			}
			if _, err := sched.Tick(ctx); err != nil && ctx.Err() == nil {
				logWarn(rt.spec.Scope, "db %q: review triggers: %v", rt.spec.Name, err)
			}
		})
	})
	rt.note("review_triggers")
}

// settleDisabledReviews retries only failed cancellation when the entire
// review loop is off. With Review enabled the leader tick already retries.
// A successful cancellation leaves no recurring worker or trigger queue.
func (rt *databaseRuntime) settleDisabledReviews() {
	for rt.ctx.Err() == nil {
		ctx, cancel := context.WithTimeout(rt.ctx, 5*time.Second)
		err := rt.deepCoordinator().Resume(ctx)
		cancel()
		if err == nil || rt.ctx.Err() != nil {
			return
		}
		logWarn(rt.spec.Scope, "db %q: stop disabled reviews: %v", rt.spec.Name, err)
		if rt.cfg.Review.Enabled {
			return
		}
		select {
		case <-rt.ctx.Done():
			return
		case <-time.After(reviewTriggerTick):
		}
	}
}

// reviewScheduler is the database's trigger loop and its sources.
func (rt *databaseRuntime) reviewScheduler(store *trigger.Store) *trigger.Scheduler {
	name := rt.spec.Name
	hist := histstore.Resolve(rt.spec.Pool)
	days := rt.cfg.Review.CalendarDays
	if rt.cfg.Review.DeepReview.Enabled {
		days = rt.cfg.Review.DeepReview.ScheduleDays
	}
	sources := []trigger.Source{
		trigger.EnrollmentSource(store, hist, name),
		trigger.CalendarSource(store, name, days),
		trigger.RegressionSource(store, name),
		trigger.CostGrowthSource(hist, name),
		trigger.InstanceSource(store, name, rt.reviewInstanceFacts),
	}
	return &trigger.Scheduler{Store: store, Database: name, Owner: reviewTriggerOwner(),
		Interval: time.Duration(rt.cfg.Review.MinIntervalHours) * time.Hour,
		Lease:    reviewTriggerLease, Reviewer: rt.reviewTriggerReviewer(),
		Sources: sources, SourceEvery: reviewTriggerSourceEvery,
		Log: func(level, format string, args ...any) {
			logStructured(level, rt.spec.Scope, format, args...)
		}}
}

// reviewTriggerOwner names this sidecar on its claims: the leader's holder
// id when there is one, else host and process.
func reviewTriggerOwner() string {
	if el := currentFleetLeader(); el != nil && el.Holder() != "" {
		return el.Holder()
	}
	host, _ := os.Hostname()
	return fmt.Sprintf("%s:%d", host, os.Getpid())
}

// rubricReviewer attaches the trigger before grading. With Deep Review
// enabled, the grade transaction also records the pending investigation.
type rubricReviewer struct {
	base    rubric.Runner
	runtime *databaseRuntime
}

func (rt *databaseRuntime) reviewTriggerReviewer() trigger.Reviewer {
	runner := rubric.Runner{Store: rubric.NewStore(rt.spec.Pool),
		Rubric: rubric.V1(), Database: rt.spec.Name, Loader: rt.reviewLoader()}
	if rt.cfg.Review.Enabled && rt.cfg.Review.DeepReview.Enabled {
		runner.OnGrade = rt.deepCoordinator().Enqueue
	}
	return rubricReviewer{runtime: rt, base: runner}
}

func (r rubricReviewer) Review(ctx context.Context, run trigger.Run) (int64, error) {
	// A stop may have arrived on another replica since the request. Leave
	// the claim in the queue without grading, reserving tokens or reading
	// a pack until the durable latch has been cleared.
	for _, t := range run.Triggers {
		if t.Kind != trigger.KindEnrollment || t.Key != "requested" {
			continue
		}
		if r.runtime == nil {
			return 0, errors.New("no runtime to check the requested investigation")
		}
		stop, err := executor.ReadStopState(ctx, r.runtime.controlPool())
		if err != nil {
			return 0, fmt.Errorf("check stop before the requested investigation: %w", err)
		}
		if stop == executor.StopSet {
			return 0, trigger.ErrBusy
		}
	}
	runner := r.base
	runner.OnStart = run.OnStart
	out, err := runner.Run(ctx, rubric.KindReview, run.Kinds())
	if errors.Is(err, rubric.ErrRunning) {
		return 0, fmt.Errorf("%w: %v", trigger.ErrBusy, err)
	}
	if err == nil && r.runtime != nil && r.runtime.cfg.Review.DeepReview.Enabled {
		rt := r.runtime
		if deepErr := rt.deepCoordinator().Run(ctx, out); deepErr != nil {
			// The grade and trigger were recorded. Releasing the trigger here
			// would duplicate the completed grade and charge a second episode.
			logWarn(rt.spec.Scope, "db %q: review %d: %v", rt.spec.Name, out.RunID, deepErr)
		}
		rt.evaluateReviewGate(ctx)
	}
	return out.RunID, err
}

// reviewInstanceFacts are the instance's size facts from cloud telemetry;
// without a cloud adapter they are unavailable (never guessed).
func (rt *databaseRuntime) reviewInstanceFacts(context.Context) (trigger.Facts, bool,
	error) {
	if rt.cloud == nil {
		return trigger.Facts{}, false, nil
	}
	s := rt.cloud.Status().Sample
	if s == nil || s.Serverless {
		return trigger.Facts{}, false, nil
	}
	f := trigger.Facts{Class: s.InstanceClass, VCPUs: s.VCPUs, Source: s.Provider}
	if s.MemoryTotalBytes != nil {
		f.MemoryBytes = int64(s.MemoryTotalBytes.Value)
	}
	if f == (trigger.Facts{Source: s.Provider}) {
		return trigger.Facts{}, false, nil
	}
	return f, true, nil
}

const (
	reviewTriggerErrorsMetric = "pg_sage_review_trigger_fire_errors_total"
	reviewRunsMetric          = "pg_sage_review_runs_total"
)

// writeReviewTriggerMetrics exports the failed trigger inserts by kind and
// the trigger-started runs by cause.
func writeReviewTriggerMetrics(b *strings.Builder) {
	writeReviewTriggerCounts(b, trigger.FireErrors(), trigger.RunsStarted())
}

// writeReviewTriggerCounts exports errs by kind and runs by cause; an
// empty map writes no family.
func writeReviewTriggerCounts(b *strings.Builder, errs map[trigger.Kind]int64,
	runs map[string]int64) {
	if len(errs) > 0 {
		kinds := make([]string, 0, len(errs))
		for k := range errs {
			kinds = append(kinds, string(k))
		}
		sort.Strings(kinds)
		metricsreg.Header(b, reviewTriggerErrorsMetric)
		for _, k := range kinds {
			writeSample(b, reviewTriggerErrorsMetric, []labelPair{{"kind", k}},
				errs[trigger.Kind(k)])
		}
		b.WriteString("\n")
	}
	if len(runs) > 0 {
		metricsreg.Header(b, reviewRunsMetric)
		for _, cause := range []string{"calendar", "event"} {
			if n, ok := runs[cause]; ok {
				writeSample(b, reviewRunsMetric, []labelPair{{"cause", cause}}, n)
			}
		}
		b.WriteString("\n")
	}
}

func (rt *databaseRuntime) deepCoordinator() *coordinator.Coordinator {
	d := modelpass.Deps{Price: llm.PricingFrom(rt.cfg.LLM.Pricing),
		Store: modelpass.NewStore(rt.spec.Pool), Parallel: 1,
		Dropped: rt.reviewGate().ModelPassDropped}
	if rt.llmManager != nil {
		if client := rt.llmManager.ForPurpose(llm.PurposeReview); client != nil && client.IsEnabled() {
			d.Model, d.ModelName = client, client.Model()
		}
		if rt.cfg.LLM.ReviewLLM.FallbackToGeneral && rt.generalLLM != nil {
			d.Fallback, d.FallbackName = rt.generalLLM, rt.generalLLM.Model()
		}
	}
	version := "unknown"
	if rt.checks != nil {
		version = fmt.Sprint(rt.pgVersion())
	}
	c := &coordinator.Coordinator{Pool: rt.spec.Pool, Database: rt.spec.Name,
		Owner:    reviewTriggerOwner(),
		Platform: rt.provider, Version: version, Model: d, Config: rt.cfg}
	if rt.cfg.Review.DeepReview.Enabled && rt.cfg.Review.HashIdentifiers &&
		(d.Model != nil || d.Fallback != nil) {
		// The install's key lives in the control database (the meta database
		// in meta mode), never in each monitored member.
		c.PseudonymKey = workloadPseudonymKey(rt.spec.ControlPool)
	}
	c.Experiment, c.ExperimentReason = rt.reviewExperiment()
	return c
}
