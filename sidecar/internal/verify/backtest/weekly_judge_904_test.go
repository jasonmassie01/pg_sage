package backtest

import (
	"context"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/verify"
)

// Independent in-memory tests against 904b81e28d101abcb777d12faa151b43618a18c1.
// Only the observation seam, fixture sampler, replay and invariant checks are shared.
// No persistent state exists. Each parallel row owns its histories and accumulators.
const j904N = 200

func TestWeeklyJudge904Published(t *testing.T) {
	if InjectedDrop != 0.30 || FixtureCycle != 5*time.Minute || DefaultPlacebos != 300 ||
		placeboCriterion.MinGainPct != 20 || placeboCriterion.RegressPct != 15 ||
		placeboCriterion.Window != 2*time.Hour ||
		placeboCriterion.HardMax != 72*time.Hour ||
		verify.DefaultAlpha != 0.05 || FixtureDays != 35 {
		t.Fatal("published sampling or decision criteria changed")
	}
	for _, f := range []struct {
		name string
		seed int64
	}{
		{FixtureSeasonalWeek, 2677184769},
		{FixtureTrafficShift, 2592262286},
		{FixtureNoisyNeighbour, 2990600224},
		{FixtureDeployBreaks, 2407021684},
		{FixtureWeeklyOnly, 2544093774},
	} {
		t.Run(f.name, func(t *testing.T) {
			t.Parallel()
			j904Published(t, f.name, f.seed)
		})
	}
}

// Wilson intervals are descriptive within one row. No pooling of arms, fixtures or repeats.
func j904Rate(k, n int) string {
	if n == 0 {
		return "0/0 NA"
	}
	const z = 1.959963984540054
	x, size := float64(k), float64(n)
	center := (x + z*z/2) / (size + z*z)
	radius := z * math.Sqrt(x*(1-x/size)+z*z/4) / (size + z*z)
	return fmt.Sprintf("%d/%d=%.3f%%[%.3f,%.3f]", k, n, 100*x/size,
		100*max(0, center-radius), 100*min(1, center+radius))
}

type j904Counts struct {
	n, excluded, improved, regressed, neutral, missed, detected int
}

func (c *j904Counts) record(excluded bool, raw, inj string) {
	c.n++
	if excluded {
		c.excluded++
		return
	}
	switch raw {
	case verify.OutcomeImproved:
		c.improved++
	case verify.OutcomeRegressed:
		c.regressed++
	case verify.OutcomeNeutral:
		c.neutral++
	default:
		c.missed++
	}
	if inj == verify.OutcomeImproved {
		c.detected++
	}
}

func (c j904Counts) usable() int { return c.n - c.excluded }

func (c j904Counts) fails() bool {
	n := c.usable()
	return n == 0 || 100*(c.improved+c.regressed) > 2*n || 100*c.detected < 90*n
}

func (c j904Counts) report(t *testing.T, label string) {
	t.Helper()
	n := c.usable()
	if c.improved+c.regressed+c.neutral+c.missed != n {
		t.Fatalf("%s accounting mismatch %+v", label, c)
	}
	t.Logf("%s N=%d excluded=%d usable=%d improved=%d regressed=%d neutral=%d "+
		"abstain=%d false=%s detected=%s (Wilson95 percent)", label, c.n, c.excluded,
		n, c.improved, c.regressed, c.neutral, c.missed,
		j904Rate(c.improved+c.regressed, n), j904Rate(c.detected, n))
}

type j904PublishedRows struct {
	original, candidate, scheduled, sparse j904Counts
}

func j904Published(t *testing.T, name string, seed int64) {
	t.Helper()
	ctx := context.Background()
	h, err := Fixture(name)
	if err != nil {
		t.Fatal(err)
	}
	cfg := fixtureConfig(name, seed)
	w, err := replayWindow(ctx, h, cfg, cfg.Now())
	if err != nil {
		t.Fatal(err)
	}
	draws, err := drawFor(ctx, h, cfg, w)
	if err != nil || len(draws) != 300 {
		t.Fatalf("fixture=%s seed=%d draws=%d err=%v", name, seed, len(draws), err)
	}
	t.Logf("fixture=%s seed=%d", name, seed)
	var rows j904PublishedRows
	for i, p := range draws {
		rows.add(t, h, p, i, name)
	}
	rows.original.report(t, "ordinary")
	rows.candidate.report(t, "candidate")
	rows.scheduled.report(t, "scheduled_subset")
	if name == FixtureWeeklyOnly {
		rows.sparse.report(t, "weekly_tables_all_routes")
		if rows.scheduled.n == 0 || rows.sparse.n == 0 {
			t.Error("no weekly observations")
		}
	} else if rows.scheduled.n != 0 || rows.original != rows.candidate {
		t.Error("ordinary fixture changed")
	}
	if rows.candidate.fails() {
		t.Error("fixture exceeds 2 percent false or falls below 90 percent detection")
	}
}

func (rows *j904PublishedRows) add(t *testing.T, h *Memory, p Placebo, i int, name string) {
	t.Helper()
	plan := trialChoose(t, h, p)
	base, err := replay(context.Background(), h, p, FixtureCycle)
	if err != nil {
		t.Fatalf("i=%d replay error %v", i, err)
	}
	got := trialObserve(t, plan, h, assumedMechanism{})
	a, b := got.Null.Outcome, got.Injected.Outcome
	if base.excluded != got.Excluded {
		t.Fatalf("i=%d eligibility differs from original replay", i)
	}
	if plan.Start.IsZero() {
		if a != base.v2 || b != base.v2Injected {
			t.Fatalf("i=%d fallback changed %+v to %+v", i, base, got)
		}
	} else {
		j904Audit(t, p, plan, got)
		rows.scheduled.record(got.Excluded, a, b)
	}
	if name == FixtureWeeklyOnly && (p.Table == "public.t5" || p.Table == "public.t6") {
		rows.sparse.record(got.Excluded, a, b)
	}
	c := &rows.candidate
	firstFalse := falsePositive(a) && c.improved+c.regressed == 0
	firstMiss := b != verify.OutcomeImproved && c.detected == c.usable()
	if !got.Excluded && (firstFalse || firstMiss) {
		t.Logf("first_false=%t first_miss=%t i=%d action=%s targets=%v slot=%s pair=%+v",
			firstFalse, firstMiss, i, p.At, p.Targets, plan.Start, got)
		j904Repeat(t, h, p, got)
	}
	rows.original.record(base.excluded, base.v2, base.v2Injected)
	c.record(got.Excluded, a, b)
}

func j904Audit(t *testing.T, p Placebo, plan trialPlan, got trialPair) {
	t.Helper()
	if p.Kind == verify.AttributionGlobal {
		t.Fatal("global draw routed weekly")
	}
	for _, d := range []trialDecision{got.Null, got.Injected} {
		if inconclusive(d.Outcome) && d.Reason == "" {
			t.Fatalf("abstained without an explanation %+v", got)
		}
		if d.Looks > 0 || !inconclusive(d.Outcome) {
			trialMeasured(t, d, plan.End.Sub(p.At))
			width := time.Duration(d.PostBuckets) * FixtureCycle
			if d.Weeks != len(plan.Previous) || width != plan.End.Sub(plan.Start) ||
				d.RefBuckets != d.PostBuckets*d.Weeks {
				t.Fatalf("decision used the wrong support %+v", d)
			}
		}
	}
}

func j904Repeat(t *testing.T, h *Memory, p Placebo, first trialPair) {
	t.Helper()
	got := trialObserve(t, trialChoose(t, h, p), h, assumedMechanism{})
	if got != first {
		t.Errorf("repeat disagreement first=%+v repeat=%+v", first, got)
		return
	}
	t.Log("fresh forecast and observation reproduced the pair, excluded from counts")
}

func TestWeeklyJudge904Timing(t *testing.T) {
	for _, design := range []struct {
		mode string
		seed uint64
	}{
		{"whole", 2034036076},
		{"flat", 2209461439},
		{"older", 2018292131},
		{"ongoing", 2630160844},
	} {
		for _, side := range []string{"prior", "post"} {
			t.Run(design.mode+"_"+side, func(t *testing.T) {
				t.Parallel()
				j904Timing(t, design.mode, design.seed, side == "prior")
			})
		}
	}
}

type j904TimingRow struct {
	n, gain, loss, abstain, neutral, aligned, wrong, secondary int
}

func (s j904Design) want() string {
	if s.metric == j904Gain {
		return verify.OutcomeImproved
	}
	return verify.OutcomeRegressed
}

func (s j904Design) matches(d trialDecision) bool {
	if d.Outcome != s.want() {
		return false
	}
	switch s.metric {
	case j904Time:
		return d.Reason == verify.ReasonV2TimeGuardrail
	case j904Loss:
		return d.Reason == verify.ReasonV2Regression
	default:
		return true
	}
}

func (r *j904TimingRow) account(s j904Design, changed, aligned trialPair) {
	r.n++
	switch changed.Null.Outcome {
	case verify.OutcomeImproved:
		r.gain++
	case verify.OutcomeRegressed:
		r.loss++
	case verify.OutcomeNeutral:
		r.neutral++
	default:
		r.abstain++
	}
	if s.matches(aligned.Null) {
		r.aligned++
	} else if falsePositive(aligned.Null.Outcome) {
		r.wrong++
	}
	if changed.Injected.Outcome == verify.OutcomeImproved {
		r.secondary++
	}
}

func (r j904TimingRow) report(t *testing.T, name string) {
	t.Helper()
	if r.gain+r.loss+r.abstain+r.neutral != r.n || r.n == 0 {
		t.Fatalf("%s empty row or inconsistent denominator %+v", name, r)
	}
	t.Logf("%s N=%d excluded=0 false=%s improved=%d regressed=%d abstain=%d neutral=%d "+
		"clean_correct=%s clean_wrong_verdict=%d extra_drop_improved=%s Wilson95 percent",
		name, r.n, j904Rate(r.gain+r.loss, r.n), r.gain, r.loss, r.abstain, r.neutral,
		j904Rate(r.aligned, r.n), r.wrong, j904Rate(r.secondary, r.n))
	if r.gain+r.loss > 0 {
		t.Errorf("%s credited an observed off-action change", name)
	}
	if 100*r.aligned < 90*r.n {
		t.Errorf("%s sustained twin detection below 90%%", name)
	}
}

func j904Timing(t *testing.T, mode string, seed uint64, prior bool) {
	t.Helper()
	t.Logf("mode=%s seed=%d prior=%t", mode, seed, prior)
	var total j904TimingRow
	var metrics [3]j904TimingRow
	for i := range j904N {
		s := j904Draw(mode, seed, prior, i)
		off, aligned := s.history(false), s.history(true)
		s.verifyTwins(t, off, aligned)
		a, b := s.observe(t, off), s.observe(t, aligned)
		r := &metrics[s.metric]
		fp := falsePositive(a.Null.Outcome) && r.gain+r.loss == 0
		miss := !s.matches(b.Null) && r.aligned == r.n
		if fp || miss {
			s.witness(t, i, fp, miss, a, b)
			j904Repeat(t, off, s.p, a)
			j904Repeat(t, aligned, s.p, b)
		}
		r.account(s, a, b)
		total.account(s, a, b)
	}
	total.report(t, "all")
	for i, label := range []string{"blocks_gain", "blocks_loss", "time_loss"} {
		metrics[i].report(t, label)
	}
}

func (s j904Design) witness(t *testing.T, i int, fp, miss bool, a, b trialPair) {
	t.Helper()
	w, k := s.edge()
	edge := s.slot.Add(-time.Duration(w)*7*day + time.Duration(k)*FixtureCycle)
	noise := int64(0)
	if s.mode == "older" || s.mode == "ongoing" {
		noise = s.noise
	}
	t.Logf("first_false=%t first_clean_miss=%t i=%d metric=%d n=%d targets=%v controls=%v "+
		"prices=%v action=%s slot=%s edge=%s levels_per_1000=[1000 edge:%d new:%d] "+
		"clean_edge=%d noise_bound=%d phase=%d off=%+v clean=%+v", fp, miss, i, s.metric,
		s.n, s.p.Targets, s.p.Controls, s.prices, s.p.At, s.slot, edge, s.cost(w, k, false),
		s.level, s.cost(w, k, true), noise, s.phase, a, b)
}
