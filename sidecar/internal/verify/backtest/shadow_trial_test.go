package backtest

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/verify"
)

// Test-only adapter. Its default is the actual released replay, with no forecast.
// A separate adapter can bind the candidate at package initialization after the red run.
// Tests never change this function. A missing binding fails on observed outcomes.
var planTrial = trialOriginal

type trialPlan struct {
	Start, End        time.Time   // both zero for the original route
	Previous          []time.Time // starts of complete pre-action reference slots
	Targets, Controls []int64
	Weights           map[int64]float64
	Observe           func(context.Context, History, verify.V2Mechanisms) (trialPair, error)
}

type trialPair struct {
	Null, Injected trialDecision
	Excluded       bool
}

type trialDecision struct {
	Outcome, Reason                string
	Delay                          time.Duration
	RefCalls, PostCalls            int64
	RefBuckets, PostBuckets, Weeks int
	Looks                          int
	Alpha                          float64
}

func trialOriginal(_ context.Context, _ History, p Placebo,
	cycle time.Duration) (trialPlan, error) {
	observe := func(ctx context.Context, h History, _ verify.V2Mechanisms) (trialPair, error) {
		r, err := replay(ctx, h, p, cycle)
		return trialPair{
			Null:     trialDecision{Outcome: r.v2},
			Injected: trialDecision{Outcome: r.v2Injected},
			Excluded: r.excluded,
		}, err
	}
	return trialPlan{Targets: p.Targets, Controls: p.Controls, Observe: observe}, nil
}

func trialChoose(t *testing.T, h History, p Placebo) trialPlan {
	t.Helper()
	cut := &trialFence{History: h, until: p.At}
	req := p
	req.Targets, req.Controls = slices.Clone(p.Targets), slices.Clone(p.Controls)
	plan, err := planTrial(context.Background(), cut, req, FixtureCycle)
	if err != nil || cut.leaked || plan.Observe == nil {
		t.Fatalf("forecast at %s: future read=%t, err=%v, plan=%+v", p.At, cut.leaked, err, plan)
	}
	if !slices.Equal(p.Targets, plan.Targets) || !slices.Equal(p.Controls, plan.Controls) {
		t.Fatalf("draw membership changed: %+v to %+v", p, plan)
	}
	if plan.Start.IsZero() != plan.End.IsZero() {
		t.Fatalf("partially defined route: %+v", plan)
	}
	if !plan.Start.IsZero() {
		trialBounds(t, p, plan)
	}
	return plan
}

func trialBounds(t *testing.T, p Placebo, plan trialPlan) {
	t.Helper()
	width := plan.End.Sub(plan.Start)
	if width < 3*FixtureCycle || plan.Start.Before(p.At) || plan.Start.After(p.At.Add(7*day)) {
		t.Fatalf("forecast beyond the next complete slot at %s: %+v", p.At, plan)
	}
	distinct := map[time.Time]bool{}
	for _, at := range plan.Previous {
		if !at.Before(p.At) || at.Add(width).After(p.At) ||
			plan.Start.Sub(at)%(7*day) != 0 || distinct[at.UTC()] {
			t.Fatalf("invalid or duplicate reference %s for %s: %+v", at, p.At, plan)
		}
		distinct[at.UTC()] = true
	}
	if len(distinct) < 3 || len(plan.Weights) != len(p.Targets) {
		t.Fatalf("missing weeks or weights: %+v", plan)
	}
	var total float64
	for _, id := range p.Targets {
		w := plan.Weights[id]
		if !(w > 0 && w <= 1) {
			t.Fatalf("target %d weight %g", id, w)
		}
		total += w
	}
	if !(total > 1-1e-10 && total < 1+1e-10) {
		t.Fatalf("target weights sum to %g", total)
	}
}

func trialObserve(t *testing.T, plan trialPlan, h History, m verify.V2Mechanisms) trialPair {
	t.Helper()
	targets, controls := slices.Clone(plan.Targets), slices.Clone(plan.Controls)
	history, weights := slices.Clone(plan.Previous), maps.Clone(plan.Weights)
	pair, err := plan.Observe(context.Background(), h, m)
	if err != nil {
		t.Fatalf("observe %s: %v", plan.Start, err)
	}
	if !slices.Equal(targets, plan.Targets) || !slices.Equal(controls, plan.Controls) ||
		!slices.Equal(history, plan.Previous) || !maps.Equal(weights, plan.Weights) {
		t.Fatalf("observation mutated the forecast: %+v", plan)
	}
	for _, d := range []trialDecision{pair.Null, pair.Injected} {
		if !falsePositive(d.Outcome) && !inconclusive(d.Outcome) &&
			d.Outcome != verify.OutcomeNeutral {
			t.Fatalf("unknown outcome %q in %+v", d.Outcome, pair)
		}
	}
	return pair
}

type trialCounts struct {
	Before, After, Delayed Counts
}

func TestShadowPublished(t *testing.T) {
	for _, name := range []string{FixtureWeeklyOnly, FixtureSeasonalWeek,
		FixtureTrafficShift, FixtureNoisyNeighbour, FixtureDeployBreaks} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			h, err := Fixture(name)
			if err != nil {
				t.Fatal(err)
			}
			cfg := fixtureConfig(name, 1)
			w, err := replayWindow(ctx, h, cfg, cfg.Now())
			if err != nil {
				t.Fatal(err)
			}
			draws, err := drawFor(ctx, h, cfg, w)
			if err != nil || len(draws) != 300 {
				t.Fatalf("published cohort: n=%d err=%v", len(draws), err)
			}
			var counts trialCounts
			for i, p := range draws {
				counts.compare(t, h, p, i+1)
			}
			counts.check(t, name)
		})
	}
}

func (c *trialCounts) compare(t *testing.T, h History, p Placebo, n int) {
	t.Helper()
	plan := trialChoose(t, h, p) // Commit to one route before either replay.
	before, err := replay(context.Background(), h, p, FixtureCycle)
	if err != nil {
		t.Fatalf("draw %d original: %v", n, err)
	}
	after := trialObserve(t, plan, h, assumedMechanism{})
	a, b := after.Null.Outcome, after.Injected.Outcome
	if before.excluded != after.Excluded {
		t.Fatalf("draw %d exclusion changed: %+v to %+v", n, before, after)
	}
	tally(&c.Before, before.excluded, before.v2, before.v2Injected)
	tally(&c.After, after.Excluded, a, b)
	if plan.Start.IsZero() {
		if a != before.v2 || b != before.v2Injected {
			t.Fatalf("draw %d ordinary replay changed: %+v to %+v", n, before, after)
		}
		return
	}
	tally(&c.Delayed, after.Excluded, a, b)
	t.Logf("draw=%d action=%s targets=%v slot=%s..%s weeks=%d original=%s/%s "+
		"null=%+v injected=%+v", n, p.At, p.Targets, plan.Start, plan.End,
		len(plan.Previous), before.v2, before.v2Injected, after.Null, after.Injected)
	if after.Excluded || p.Kind == verify.AttributionGlobal {
		t.Fatalf("draw %d unexpected delayed comparison: %+v", n, p)
	}
	for _, d := range []trialDecision{after.Null, after.Injected} {
		if !inconclusive(d.Outcome) {
			trialMeasured(t, d, plan.End.Sub(p.At))
		} else if d.Reason == "" {
			t.Fatalf("draw %d unexplained abstention: %+v", n, d)
		}
	}
}

func trialMeasured(t *testing.T, d trialDecision, wait time.Duration) {
	t.Helper()
	if d.Delay != wait || d.RefCalls <= 0 || d.PostCalls <= 0 || d.Weeks < 3 ||
		d.RefBuckets < 3 || d.PostBuckets < 3 || d.Looks != 1 ||
		!(d.Alpha > 0 && d.Alpha <= verify.DefaultAlpha) {
		t.Fatalf("unsupported weekly decision after %s: %+v", wait, d)
	}
}

func (c trialCounts) check(t *testing.T, name string) {
	t.Helper()
	want := Counts{Placebos: 300, Injected: 300, Detected: 300}
	switch name {
	case FixtureWeeklyOnly:
		want.Detected, want.Inconclusive = 223, 77
	case FixtureNoisyNeighbour:
		want.Detected, want.Inconclusive, want.FalsePositives = 298, 10, 3
	case FixtureDeployBreaks:
		want.Detected, want.Injected, want.Excluded = 247, 247, 53
	}
	t.Logf("72h=%+v shadow=%+v weekly_route=%+v", c.Before, c.After, c.Delayed)
	trialIntervals(t, "72h", c.Before)
	trialIntervals(t, "shadow", c.After)
	trialIntervals(t, "weekly_route", c.Delayed)
	if c.Before != want {
		t.Fatalf("original replay drift: got %+v want %+v", c.Before, want)
	}
	if name != FixtureWeeklyOnly && (c.Delayed.Placebos != 0 || c.After != c.Before) {
		t.Errorf("ordinary fixture changed: %+v", c)
	}
	if c.After.Injected != want.Injected || c.After.Placebos != want.Placebos ||
		c.After.Excluded != want.Excluded || c.After.Usable() <= 0 {
		t.Fatalf("changed denominator: %+v", c)
	}
	if 100*c.After.Detected < 90*c.After.Injected ||
		100*c.After.FalsePositives > 2*c.After.Usable() {
		t.Errorf("shadow detected %d/%d, false %d/%d: need >=90%% and <=2%%",
			c.After.Detected, c.After.Injected, c.After.FalsePositives, c.After.Usable())
	}
}

func trialIntervals(t *testing.T, route string, c Counts) {
	t.Helper()
	if c.Injected == 0 || c.Usable() == 0 {
		t.Logf("%s has no usable draws", route)
		return
	}
	d, n, f, u := c.Detected, c.Injected, c.FalsePositives, c.Usable()
	t.Logf("%s Wilson 95%% detected=%d/%d [%.2f%%,%.2f%%] false=%d/%d [%.2f%%,%.2f%%]",
		route, d, n, 100*(1-WilsonUpper(n-d, n)), 100*WilsonUpper(d, n),
		f, u, 100*(1-WilsonUpper(u-f, u)), 100*WilsonUpper(f, u))
}
