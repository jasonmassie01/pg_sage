package backtest

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/pg-sage/sidecar/internal/verify"
)

// One offline observation of the precommitted slot. All consequences are
// descriptive. No timers, stores, actions, retries or watch updates are involved.
// Both arms receive the same immutable history and independent mechanism evidence.
func (f weeklyForecast) observe(ctx context.Context, h History,
	reader verify.V2Mechanisms) (trialPair, error) {
	if err := ctx.Err(); err != nil {
		return trialPair{}, err
	}
	if h == nil {
		return trialPair{}, errors.New("cannot observe a missing history")
	}
	// The route is already frozen. Scheduled draws use only the ordinary
	// replay's eligibility bit, including any reset seen by a later look.
	r, err := replay(ctx, h, f.step, f.cycle)
	if err != nil {
		return trialPair{}, err
	}
	if f.start.IsZero() {
		return trialPair{Null: trialDecision{Outcome: r.v2},
			Injected: trialDecision{Outcome: r.v2Injected}, Excluded: r.excluded}, nil
	}
	if r.excluded {
		pair := f.miss(verify.ReasonEpochBreak)
		pair.Excluded = true
		return pair, nil
	}
	if reader == nil {
		return trialPair{}, errors.New("weekly comparison needs independent mechanism evidence")
	}
	data, reason, err := f.read(ctx, h)
	if err != nil {
		return trialPair{}, err
	}
	if reason != "" {
		return f.miss(reason), nil
	}
	mech, err := reader.CheckMechanism(ctx, verify.MechanismInput{
		Class: verify.MechanismIndexCreate, ExecutedAt: f.step.At, Cycle: f.cycle,
		Targets: slices.Clone(f.step.Targets),
	}, f.end)
	if err != nil {
		return trialPair{}, fmt.Errorf("read weekly mechanism evidence: %w", err)
	}
	if !mech.Passed() || !sameQueries(mech.Counted, f.step.Targets) {
		return f.miss("mechanism did not confirm all original targets: " + mech.Reason), nil
	}
	if err := ctx.Err(); err != nil {
		return trialPair{}, err
	}
	return f.compare(data, mech)
}

func sameQueries(a, b []int64) bool {
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}

// Preserve scheduled delay even if no complete observation was available.
func (f weeklyForecast) miss(reason string) trialPair {
	miss := trialDecision{Outcome: verify.OutcomeInsufficient, Reason: reason,
		Delay: f.end.Sub(f.step.At), Weeks: len(f.previous)}
	return trialPair{Null: miss, Injected: miss}
}

type weeklyEvidence struct {
	pre, post verify.Series
}

// Recheck the full interval at observation time. A reset, missing observation
// or other execution can invalidate a previously credible forecast. Actions
// can affect controls or have unknown scope, so any intervening execution vetoes.
func (f weeklyForecast) read(ctx context.Context, h History) (weeklyEvidence, string, error) {
	var empty weeklyEvidence
	// The first bucket label is an interval end. Require the entire
	// precommitted slot instead of scaling a partially treated cycle.
	if f.start.Add(-f.cycle).Before(f.step.At) {
		return empty, "first weekly interval starts before the action", nil
	}
	// A split job or one clipped by the completed-hour cutoff can already
	// reflect a new level. Never judge against older weeks alone.
	if !f.previous[len(f.previous)-1].Equal(f.start.Add(-calendarWeek)) {
		return empty, "immediately preceding weekly slot missing from references", nil
	}
	from := f.previous[0]
	// Counters use end labels. Executions can affect the entire first interval.
	firstStart := from.Add(-f.cycle)
	first, last, ok, err := h.Span(ctx)
	if err != nil {
		return empty, "", fmt.Errorf("read observation extent: %w", err)
	}
	if !ok || first.After(firstStart) {
		return empty, "reference history unavailable", nil
	}
	if last.Before(f.end) {
		return empty, "weekly slot extends beyond observed history", nil
	}
	actions, err := h.Actions(ctx, firstStart, f.end)
	if err != nil {
		return empty, "", fmt.Errorf("check executions across weekly comparison: %w", err)
	}
	if len(actions) != 0 {
		return empty, "another execution crossed the comparison interval", nil
	}
	ids := idsOf(f.step)
	w, err := h.Window(ctx, ids, from, f.end, f.cycle)
	if err != nil {
		return empty, "", fmt.Errorf("read weekly counters and intervening gap: %w", err)
	}
	if w.EpochBreak {
		return empty, verify.ReasonEpochBreak, nil
	}
	if !completeCycles(w.Series, ids, from, f.end, f.cycle) || !f.matchingCycles(h, w.Series, ids) {
		return empty, "incomplete or invalid counter history", nil
	}
	data := weeklyEvidence{pre: f.references(w.Series, from, ids), post: verify.Series{}}
	start := int(f.start.Sub(from) / f.cycle)
	for _, id := range ids {
		data.post[id] = w.Series[id][start:]
	}
	return data, f.support(data, w.Series), nil
}

func (f weeklyForecast) support(data weeklyEvidence, history verify.Series) string {
	// Every selected control must contribute to both medians at every
	// timestamp. The caller already required at least MinControls.
	for _, id := range idsOf(f.step) {
		if !slices.Equal(data.pre[id], f.reference[id]) {
			return "target or control history changed after forecasting"
		}
		if !activeReadings(data.pre[id]) || !activeReadings(data.post[id]) {
			return "incomplete target or control support in the matched slots"
		}
	}
	// Verify silence from the first idle label of the preceding slot,
	// including any pre-action portion beyond the completed-hour cutoff.
	quiet := f.end.Add(-calendarWeek)
	for _, id := range f.step.Targets {
		for _, b := range history[id] {
			if !b.Start.Before(quiet) && b.Start.Before(f.start) && b.Calls > 0 {
				return "target activity moved outside the predicted slot"
			}
		}
	}
	return f.withinJobBreak(data)
}

func activeReadings(bs []verify.Bucket) bool {
	if len(bs) < verify.DefaultMinBuckets {
		return false
	}
	for _, b := range bs {
		if b.Calls <= 0 || b.Blocks <= 0 || b.TotalMs <= 0 {
			return false
		}
	}
	return true
}

// Each arm has one terminal look. Both use the original backtest's injection
// function on exactly the same scheduled target buckets. Re-observation is
// deterministic and has no durable alpha budget or operational side effect.
func (f weeklyForecast) compare(data weeklyEvidence, mech verify.Mechanism) (trialPair, error) {
	look, _, err := verify.SpendLook(verify.AlphaSpend{}, verify.DefaultAlpha, 1, true)
	if err != nil {
		return trialPair{}, fmt.Errorf("allocate single weekly look: %w", err)
	}
	null, err := f.judge(data, mech, look)
	if err != nil {
		return trialPair{}, fmt.Errorf("weekly null: %w", err)
	}
	inj := injected{at: f.step.At, targets: f.step.Targets}
	data.post = inj.scaled(data.post)
	drop, err := f.judge(data, mech, look)
	if err != nil {
		return trialPair{}, fmt.Errorf("weekly injection: %w", err)
	}
	return trialPair{Null: null, Injected: drop}, nil
}

// Pool the real five-minute readings of only the matched historical slots
// as Pre. Do not shift the full waiting interval into its own reference or
// turn an hourly rollup into multiple samples. Keep original timestamps for
// the concurrent control subtraction and the changepoint scan.
func (f weeklyForecast) judge(data weeklyEvidence, mech verify.Mechanism,
	look verify.Look) (trialDecision, error) {
	c := placeboCriterion
	c.TargetIDs = f.step.Targets
	in := verify.AttributionInput{
		Kind: f.step.Kind, Targets: c.TargetIDs, Controls: f.step.Controls, Weights: f.weights,
		Pre: data.pre, Post: data.post, RegressPct: c.RegressPct, Alpha: look.Alpha,
	}
	a, err := verify.Attribute(in)
	if err != nil {
		return trialDecision{}, fmt.Errorf("attribute matched periods: %w", err)
	}
	scan, err := f.scan(in)
	if err != nil {
		return trialDecision{}, fmt.Errorf("scan matched periods: %w", err)
	}
	if a.Measured && (a.Controls != len(f.step.Controls) || !a.Guardrail.Measured) {
		a = verify.Attribution{Reason: "missing matched controls or time guardrail"}
	}
	state := verify.WatchState{ExecutedAt: f.step.At, Table: f.step.Table,
		Criterion: c, FrozenWeights: f.weights, Window: f.end.Sub(f.start)}
	v := verify.JudgeV2(state, verify.V2Evidence{Attribution: a, Mechanism: mech,
		Contamination: scan, Look: look})
	// Keep only the measurement. In particular discard Retain and Revert.
	d := trialDecision{Outcome: v.Outcome, Reason: v.Reason, Delay: f.end.Sub(f.step.At),
		Weeks: len(f.previous), Looks: look.Index, Alpha: look.Spent}
	d.RefCalls, d.RefBuckets = weeklyTotals(data.pre, c.TargetIDs)
	d.PostCalls, d.PostBuckets = weeklyTotals(data.post, c.TargetIDs)
	if reason := f.checkWorkload(data, d); reason != "" {
		d.Outcome, d.Reason = verify.OutcomeInsufficient, reason
	}
	return d, nil
}

// The activity check requires complete, simultaneous target observations.
// Each start thus counts once across the pool, regardless of target count.
func weeklyTotals(s verify.Series, ids []int64) (int64, int) {
	var calls int64
	for _, id := range ids {
		for _, b := range s[id] {
			calls += b.Calls
		}
	}
	return calls, len(s[ids[0]])
}

type weeklyCost struct{ blocks, ms float64 }

// Sum work and calls separately so redistributing calls across cycles
// cannot change a statement's cost for the same completed workload.
func weeklyPerCall(bs []verify.Bucket) weeklyCost {
	var calls, blocks, ms float64
	for _, b := range bs {
		calls += float64(b.Calls)
		blocks += b.Blocks
		ms += b.TotalMs
	}
	return weeklyCost{blocks / calls, ms / calls}
}

// Match the verifier's median in log space, including even control counts.
func weeklyMedian(ratios []float64) float64 {
	slices.Sort(ratios)
	i := len(ratios) / 2
	if len(ratios)%2 != 0 {
		return ratios[i]
	}
	return math.Sqrt(ratios[i-1]) * math.Sqrt(ratios[i])
}

// This is a veto only. A cycle verdict must also hold against every
// complete pre-action week, before and after control adjustment. Neither
// an old level shift nor a rising control alone establishes a gain.
func (f weeklyForecast) checkWorkload(data weeklyEvidence, d trialDecision) string {
	if d.Outcome != verify.OutcomeImproved && d.Outcome != verify.OutcomeRegressed {
		return ""
	}
	for i, at := range f.previous {
		raw, relative := f.weeklyRatios(data, i*d.PostBuckets, d.PostBuckets)
		if !raw.confirms(d) {
			return fmt.Sprintf("target work per call disagrees with %s vs %s", d.Outcome, at)
		}
		if !relative.confirms(d) {
			return fmt.Sprintf("adjusted work per call disagrees with %s vs %s", d.Outcome, at)
		}
	}
	// Compare the two closest active readings after scaling this arm. A
	// silent gap cannot establish the cause or exact timing of the change.
	raw, relative := f.weeklyRatios(data, d.RefBuckets-1, 1)
	if why := raw.boundaryConflict(d, "target"); why != "" {
		return why
	}
	return relative.boundaryConflict(d, "adjusted")
}

// Compare equal numbers of readings at the reference offset and the start
// of the next job. Whole jobs and boundary readings use the same weights.
func (f weeklyForecast) weeklyRatios(data weeklyEvidence, start, count int) (
	weeklyCost, weeklyCost) {
	costs := func(id int64) (weeklyCost, weeklyCost) {
		pre := weeklyPerCall(data.pre[id][start : start+count])
		return pre, weeklyPerCall(data.post[id][:count])
	}
	var before, after weeklyCost
	for _, id := range f.step.Targets {
		pre, post := costs(id)
		w := f.weights[id]
		before.blocks += w * pre.blocks
		before.ms += w * pre.ms
		after.blocks += w * post.blocks
		after.ms += w * post.ms
	}
	raw := weeklyCost{after.blocks / before.blocks, after.ms / before.ms}
	var blocks, ms []float64
	for _, id := range f.step.Controls {
		pre, post := costs(id)
		blocks = append(blocks, post.blocks/pre.blocks)
		ms = append(ms, post.ms/pre.ms)
	}
	return raw, weeklyCost{raw.blocks / weeklyMedian(blocks), raw.ms / weeklyMedian(ms)}
}

func weeklyPct(ratio float64) float64 {
	return math.Round((ratio-1)*100*1e6) / 1e6
}

// Require strict direction on the decisive metric. The whole-job checks
// above retain the materiality thresholds and time guardrail.
func (ratio weeklyCost) boundaryConflict(d trialDecision, basis string) string {
	metric, r := "blocks", ratio.blocks
	if d.Reason == verify.ReasonV2TimeGuardrail {
		metric, r = "time", ratio.ms
	}
	pct := weeklyPct(r)
	agrees := d.Outcome == verify.OutcomeImproved && pct < 0 ||
		d.Outcome == verify.OutcomeRegressed && pct > 0
	if r > 0 && !math.IsInf(pct, 0) && agrees {
		return ""
	}
	return fmt.Sprintf("%s %s per call at the weekly boundary (%+.6f%%) disagrees with %s",
		basis, metric, pct, d.Outcome)
}

// Use JudgeV2's rounding and its inclusive gain and strict regression bars.
func (ratio weeklyCost) confirms(d trialDecision) bool {
	if !(ratio.blocks > 0 && ratio.ms > 0) ||
		math.IsInf(ratio.blocks, 0) || math.IsInf(ratio.ms, 0) {
		return false
	}
	blocks, ms := weeklyPct(ratio.blocks), weeklyPct(ratio.ms)
	if d.Outcome == verify.OutcomeImproved {
		return blocks <= -placeboCriterion.MinGainPct && ms <= placeboCriterion.RegressPct
	}
	if d.Reason == verify.ReasonV2TimeGuardrail {
		return ms > placeboCriterion.RegressPct
	}
	return blocks > placeboCriterion.RegressPct
}

// A symmetric break can put the median halfway between two levels. Both
// CUSUM directions can then alarm at their first point without locating the
// break. For even lengths also scan the fixed odd prefix for a veto only.
// The effect estimate always uses the entire slot. Neither scan adds a look
// or changes the existing CUSUM and confirmation thresholds.
func (f weeklyForecast) scan(in verify.AttributionInput) (verify.Contamination, error) {
	full, err := verify.DetectContamination(in, f.step.At, f.cycle)
	n := len(in.Post[f.step.Targets[0]])
	if err != nil || full.Contaminated || n%2 != 0 || n-1 < verify.MinCusumBuckets {
		return full, err
	}
	prefix := verify.Series{}
	for id, bs := range in.Post {
		prefix[id] = bs[:n-1]
	}
	in.Post = prefix
	check, err := verify.DetectContamination(in, f.step.At, f.cycle)
	if err != nil || check.Contaminated {
		return check, err
	}
	return full, nil
}
