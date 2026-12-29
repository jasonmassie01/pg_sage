package backtest

import (
	"context"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/verify"
)

// Independent synthetic histories for the offline comparison. The gate is
// assumed to pass on both arms. None of these cases measures a real change.
func nullDraw() Placebo {
	p := trialPlacebo(trialSlot())
	p.Targets = p.Targets[:1]
	return p
}

func nullWeek(k int) time.Time {
	return trialSlot().Add(-time.Duration(k) * trialWeek)
}

func nullCost(h *Memory, ids []int64, k int, blocks int64) {
	start := nullWeek(k)
	trialEdit(h, ids, start, start.Add(trialWidth), func(iv *Interval) {
		iv.Blocks = blocks * iv.Calls
	})
}

func nullScheduled(t *testing.T, p Placebo, h *Memory) trialPair {
	t.Helper()
	plan := trialChoose(t, h, p)
	trialWantSlot(t, plan, trialSlot(), trialWidth)
	got := trialObserve(t, plan, h, assumedMechanism{})
	t.Logf("post_slots=1 null=%+v injected=%+v", got.Null, got.Injected)
	if got.Excluded {
		t.Fatalf("dropped an eligible pair: %+v", got)
	}
	return got
}

func nullSafe(t *testing.T, got trialPair) {
	t.Helper()
	if got.Excluded || (got.Null.Outcome != verify.OutcomeNeutral &&
		(!inconclusive(got.Null.Outcome) || got.Null.Reason == "")) {
		t.Fatalf("null needs neutral or an explained miss: %+v", got)
	}
	if got.Null.Outcome == verify.OutcomeNeutral {
		trialMeasured(t, got.Null, trialLead+trialWidth)
	}
}

// Reconstruct the original basis comparison separately from Observe. For
// identical IDs, alpha, weights and post data, only Seasonal changes.
func nullEvidence(t *testing.T, h *Memory, p Placebo) verify.AttributionInput {
	t.Helper()
	ctx := context.Background()
	input := verify.AttributionInput{
		Targets: p.Targets, Controls: p.Controls, Kind: p.Kind, Pre: verify.Series{},
		Alpha: verify.DefaultAlpha, RegressPct: placeboCriterion.RegressPct,
	}
	for k := 3; k >= 0; k-- {
		at := nullWeek(k)
		w, err := h.Window(ctx, idsOf(p), at, at.Add(trialWidth), FixtureCycle)
		if err != nil || w.EpochBreak {
			t.Fatalf("reference offset %d: epoch=%t err=%v", k, w.EpochBreak, err)
		}
		for _, id := range idsOf(p) {
			if len(w.Series[id]) != 24 {
				t.Fatalf("offset %d id %d missing cycles: %d", k, id, len(w.Series[id]))
			}
			if k > 0 {
				input.Pre[id] = append(input.Pre[id], w.Series[id]...)
			}
		}
		if k == 0 {
			input.Post = w.Series
		}
	}
	input.Weights = verify.FrozenWeights(input.Pre, p.Targets)
	return input
}

func nullContrast(t *testing.T, input verify.AttributionInput, basis string,
	wantPct float64, wantOutcome string) {
	t.Helper()
	a, err := verify.Attribute(input)
	if err != nil || !a.Measured || a.Basis != basis || a.Controls != len(input.Controls) ||
		!(math.Abs(a.EffectPct-wantPct) < 1e-7) {
		t.Fatalf("expected %s effect %.8f%%, got %+v err=%v", basis, wantPct, a, err)
	}
	criterion := placeboCriterion
	criterion.TargetIDs = input.Targets
	look := verify.Look{Final: true, Index: 1, Alpha: input.Alpha, Spent: input.Alpha, Fraction: 1}
	state := verify.WatchState{Criterion: criterion, Window: trialWidth}
	v := verify.JudgeV2(state, verify.V2Evidence{Attribution: a, Look: look,
		Mechanism: verify.Mechanism{Counted: input.Targets}})
	t.Logf("reference=%s target_log=%g control_log=%g effect=%g%% interval_log=[%g,%g] outcome=%s",
		basis, a.TreatedLog, a.ControlLog, a.EffectPct, a.CILow, a.CIHigh, v.Outcome)
	if v.Outcome != wantOutcome {
		t.Fatalf("reference comparison got %s, want %s", v.Outcome, wantOutcome)
	}
}

// These histories have constant support across all 24 five-minute readings
// within each week. Check every reading and report the ID sets once per slot.
func nullSupport(t *testing.T, input verify.AttributionInput, kind string) {
	t.Helper()
	for k := 3; k >= 0; k-- {
		blocks, timing := input.Controls, input.Controls
		if k == 1 || k == 2 {
			if kind == "idle" || kind == "zero_blocks" {
				blocks = blocks[:3]
			}
			if kind == "idle" || kind == "zero_time" {
				timing = timing[:3]
			}
		}
		t.Logf("first_end=%s n=24 step=5m supported_blocks=%v supported_time=%v",
			nullWeek(k), blocks, timing)
		for i := range 24 {
			var bIDs, tIDs []int64
			for _, id := range input.Controls {
				bs, index := input.Pre[id], (3-k)*24+i
				if k == 0 {
					bs, index = input.Post[id], i
				}
				b := bs[index]
				if !b.Start.Equal(nullWeek(k).Add(time.Duration(i) * FixtureCycle)) {
					t.Fatalf("unexpected cycle for %d: %+v", id, b)
				}
				if b.Calls > 0 && b.Blocks > 0 {
					bIDs = append(bIDs, id)
				}
				if b.Calls > 0 && b.TotalMs > 0 {
					tIDs = append(tIDs, id)
				}
			}
			if !slices.Equal(blocks, bIDs) || !slices.Equal(timing, tIDs) {
				t.Fatalf("week %d cycle %d blocks=%v time=%v", k, i, bIDs, tIDs)
			}
		}
	}
}

func TestWeeklyNullControlSupport(t *testing.T) {
	for _, name := range []string{"idle", "zero_blocks", "zero_time", "restored", "stable"} {
		t.Run(name, func(t *testing.T) {
			p := nullDraw()
			p.Controls = append(p.Controls, 401, -402, 403, 404)
			h := trialSeries(p, trialSlot(), trialWidth)
			extra := p.Controls[3:]
			if name != "stable" {
				nullCost(h, extra, 3, 50)
			}
			switch name {
			case "restored":
				nullCost(h, extra, 2, 200)
			case "idle", "zero_blocks", "zero_time":
				for k := 1; k <= 2; k++ {
					edit := map[string]func(*Interval){
						"idle": trialIdle, "zero_blocks": func(iv *Interval) { iv.Blocks = 0 },
						"zero_time": func(iv *Interval) { iv.Ms = 0 },
					}
					trialEdit(h, extra, nullWeek(k), nullWeek(k).Add(trialWidth), edit[name])
				}
			}
			input := nullEvidence(t, h, p)
			nullSupport(t, input, name)
			switch name {
			case "idle", "zero_blocks":
				nullContrast(t, input, verify.BasisPreWindow, -50, verify.OutcomeImproved)
			case "restored":
				nullContrast(t, input, verify.BasisPreWindow, 0, verify.OutcomeNeutral)
				nullSafe(t, nullScheduled(t, p, h))
				return
			case "stable":
				nullPositive(t, nullScheduled(t, p, h), verify.OutcomeNeutral)
				return
			}
			plan := trialChoose(t, h, p)
			got := trialObserve(t, plan, h, assumedMechanism{})
			t.Logf("scheduled=%t pair=%+v", !plan.Start.IsZero(), got)
			if plan.Start.IsZero() {
				nullFallback(t, p, h, got)
			} else {
				trialAbstention(t, got)
			}
		})
	}
}

func nullFallback(t *testing.T, p Placebo, h *Memory, got trialPair) {
	t.Helper()
	old, err := replay(context.Background(), h, p, FixtureCycle)
	if err != nil || old.excluded != got.Excluded || old.v2 != got.Null.Outcome ||
		old.v2Injected != got.Injected.Outcome || falsePositive(got.Null.Outcome) {
		t.Fatalf("fallback changed: %+v -> %+v err=%v", old, got, err)
	}
}

func nullPositive(t *testing.T, pair trialPair, want string) {
	t.Helper()
	if pair.Excluded || pair.Null.Outcome != want || pair.Injected.Outcome != verify.OutcomeImproved {
		t.Fatalf("want measured %s/improved on a supported pair, got %+v", want, pair)
	}
	for _, d := range []trialDecision{pair.Null, pair.Injected} {
		trialMeasured(t, d, trialLead+trialWidth)
		if d.PostBuckets != 24 || d.RefBuckets != 72 || d.Weeks != 3 {
			t.Fatalf("incorrect support on a complete history: %+v", d)
		}
	}
}

// Each hour has 6*(10*200+50*80)=36,000 blocks and 360 calls.
// The constant comparison has 12*30*100=36,000 blocks at the same volume.
func TestWeeklyNullHourlyWeight(t *testing.T) {
	for _, name := range []string{"balanced", "pre_mixed", "post_mixed", "both_mixed"} {
		t.Run(name, func(t *testing.T) {
			p := nullDraw()
			h := trialSeries(p, trialSlot(), trialWidth)
			for k := 3; k >= 0; k-- {
				mixed := name == "both_mixed" || k > 0 && name == "pre_mixed" ||
					k == 0 && name == "post_mixed"
				trialEdit(h, p.Targets, nullWeek(k), nullWeek(k).Add(trialWidth),
					func(iv *Interval) {
						n, cost := int64(30), int64(100)
						if mixed && iv.To.Minute()%10 == 0 {
							n, cost = 10, 200
						} else if mixed {
							n, cost = 50, 80
						}
						iv.Calls, iv.Rows, iv.Blocks, iv.Ms = n, n, n*cost, float64(10*n)
					})
			}
			input := nullEvidence(t, h, p)
			nullCheckHours(t, input, p.Targets[0])
			if name == "pre_mixed" {
				pct := 100 * (100/math.Sqrt(200*80) - 1)
				nullContrast(t, input, verify.BasisPreWindow, pct, verify.OutcomeImproved)
				start := trialSlot()
				hist, err := h.Seasonal(context.Background(), idsOf(p), start,
					start.Add(trialWidth), 3)
				if err != nil {
					t.Fatal(err)
				}
				input.Seasonal = hist
				nullContrast(t, input, verify.BasisSeasonal, 0, verify.OutcomeNeutral)
			}
			got := nullScheduled(t, p, h)
			nullSafe(t, got)
			if name == "balanced" {
				nullPositive(t, got, verify.OutcomeNeutral)
			}
		})
	}
}

func nullCheckHours(t *testing.T, input verify.AttributionInput, id int64) {
	t.Helper()
	for _, side := range [][]verify.Bucket{input.Pre[id], input.Post[id]} {
		for len(side) != 0 {
			var calls int64
			var blocks, ms float64
			for _, b := range side[:12] {
				calls += b.Calls
				blocks += b.Blocks
				ms += b.TotalMs
			}
			if calls != 360 || blocks != 36000 || ms != 3600 {
				t.Fatalf("hour at %s: %d calls, %g blocks, %g ms", side[0].Start, calls, blocks, ms)
			}
			side = side[12:]
		}
	}
}

func TestWeeklyNullPastChange(t *testing.T) {
	for _, tc := range []struct {
		name string
		ref  [3]int64
	}{
		{"stable", [3]int64{100, 100, 100}},
		{"completed", [3]int64{160, 160, 100}},
		{"drifting", [3]int64{160, 140, 120}},
		{"near_gain", [3]int64{160, 160, 124}},
		{"correlated", [3]int64{180, 150, 100}},
		{"last_only_high", [3]int64{100, 100, 160}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := nullDraw()
			h := trialSeries(p, trialSlot(), trialWidth)
			for i, price := range tc.ref {
				nullCost(h, p.Targets, 3-i, price)
				x, y := tc.ref[(i+1)%3], tc.ref[(i+2)%3]
				loo := 100 * (100/math.Sqrt(float64(x*y)) - 1)
				t.Logf("omit_week=%d descriptive_cycle_effect=%g%% weeks_left=2", 3-i, loo)
			}
			if tc.name == "completed" {
				pct := 100 * (math.Pow(1.6, -2.0/3) - 1)
				nullContrast(t, nullEvidence(t, h, p), verify.BasisPreWindow,
					pct, verify.OutcomeImproved)
			}
			got := nullScheduled(t, p, h)
			nullSafe(t, got)
			if tc.name == "stable" {
				nullPositive(t, got, verify.OutcomeNeutral)
			}
		})
	}
}

func TestWeeklyNullWholeIntervals(t *testing.T) {
	for _, lead := range []time.Duration{0, time.Minute, FixtureCycle - 1, FixtureCycle} {
		t.Run(lead.String(), func(t *testing.T) {
			p := nullDraw()
			p.At = trialSlot().Add(-lead)
			width := 3 * FixtureCycle
			h := trialSeries(p, trialSlot(), width)
			for k := 3; k >= 0; k-- {
				start := nullWeek(k)
				trialEdit(h, p.Targets, start, start.Add(width), func(iv *Interval) {
					n := int64(1)
					if iv.To.Equal(start) {
						n = 10000
					}
					iv.Calls, iv.Rows, iv.Blocks, iv.Ms = n, n, 100*n, float64(10*n)
				})
			}
			plan := trialChoose(t, h, p)
			trialWantSlot(t, plan, trialSlot(), width)
			got := trialObserve(t, plan, h, assumedMechanism{})
			if plan.Start.Add(-FixtureCycle).Before(p.At) {
				trialAbstention(t, got)
				return
			}
			if got.Excluded || got.Null.Outcome != verify.OutcomeNeutral ||
				got.Injected.Outcome != verify.OutcomeImproved {
				t.Fatalf("three wholly post-action intervals should qualify: %+v", got)
			}
			for _, d := range []trialDecision{got.Null, got.Injected} {
				trialMeasured(t, d, width+lead)
				if d.PostCalls != 10002 || d.RefCalls != 30006 ||
					d.PostBuckets != 3 || d.RefBuckets != 9 {
					t.Fatalf("incorrect credited cycle totals: %+v", d)
				}
			}
		})
	}
}

func TestWeeklyNullOriginalMask(t *testing.T) {
	var counts Counts
	for _, tc := range []struct {
		name    string
		offset  time.Duration
		exclude bool
	}{
		{"prefix", -time.Hour, true},
		{"post", FixtureCycle, true},
		{"last_in_72h", 72*time.Hour - FixtureCycle, true},
		{"exactly_72h", 72 * time.Hour, false},
		{"delayed_only", trialLead + FixtureCycle, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := nullDraw()
			h := trialSeries(p, trialSlot(), trialWidth)
			h.breaks = []time.Time{p.At.Add(tc.offset)}
			plan := trialChoose(t, h, p)
			if tc.offset > 0 {
				trialWantSlot(t, plan, trialSlot(), trialWidth)
			}
			before, err := replay(context.Background(), h, p, FixtureCycle)
			if err != nil || before.excluded != tc.exclude {
				t.Fatalf("original exclusion should be %t: %+v err=%v", tc.exclude, before, err)
			}
			got := trialObserve(t, plan, h, assumedMechanism{})
			t.Logf("original=%+v candidate=%+v", before, got)
			tally(&counts, got.Excluded, got.Null.Outcome, got.Injected.Outcome)
			if got.Excluded != before.excluded {
				t.Fatalf("changed original eligibility: %+v -> %+v", before, got)
			}
			if !got.Excluded {
				trialAbstention(t, got)
			}
		})
	}
	want := Counts{Placebos: 5, Excluded: 3, Injected: 2, Inconclusive: 2}
	if counts != want || counts.Usable() != 2 {
		t.Fatalf("pair tally changed: %+v want %+v", counts, want)
	}
}

func TestWeeklyNullControlRevisions(t *testing.T) {
	p := nullDraw()
	snapshot := trialSeries(p, trialSlot(), trialWidth)
	plan := trialChoose(t, snapshot, p)
	trialWantSlot(t, plan, trialSlot(), trialWidth)
	for _, name := range []string{"original", "revised", "one_timing", "one_idle", "post_idle"} {
		t.Run(name, func(t *testing.T) {
			// Three controls for the exact revision and four for one missing reading.
			p, plan := p, plan
			if name == "one_idle" || name == "post_idle" {
				p.Controls = append(p.Controls, 401)
				plan = trialChoose(t, trialSeries(p, trialSlot(), trialWidth), p)
				trialWantSlot(t, plan, trialSlot(), trialWidth)
			}
			t.Parallel()
			h := trialSeries(p, trialSlot(), trialWidth)
			switch name {
			case "revised":
				for k := 3; k > 0; k-- {
					nullCost(h, p.Controls, k, 50)
				}
				nullContrast(t, nullEvidence(t, h, p), verify.BasisPreWindow,
					-50, verify.OutcomeImproved)
			case "one_timing":
				trialEdit(h, p.Controls[:1], nullWeek(1), nullWeek(1).Add(FixtureCycle),
					func(iv *Interval) { iv.Ms *= 2 })
			case "one_idle":
				trialEdit(h, p.Controls[:1], nullWeek(2), nullWeek(2).Add(FixtureCycle), trialIdle)
			case "post_idle":
				trialEdit(h, p.Controls[:1], nullWeek(0), nullWeek(0).Add(FixtureCycle), trialIdle)
			}
			got := trialObserve(t, plan, h, assumedMechanism{})
			if name == "original" {
				nullPositive(t, got, verify.OutcomeNeutral)
			} else {
				trialAbstention(t, got)
			}
		})
	}
}

func TestWeeklyNullControlDrift(t *testing.T) {
	for _, tc := range []struct {
		name             string
		target, controls int64
		gap              bool
	}{
		{"gap_only", 100, 100, true},
		{"during_gap_and_slot", 100, 200, true},
		{"slot_only", 100, 200, false},
		{"exact_relative_gain", 100, 125, false},
		{"below_relative_gain", 100, 124, false},
		{"below_absolute_gain", 81, 125, false},
		{"exact_absolute_gain", 80, 100, false},
		{"common_shift", 70, 70, false},
		{"common_shift_with_gain", 56, 70, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := nullDraw()
			h := trialSeries(p, trialSlot(), trialWidth)
			if tc.gap {
				trialEdit(h, p.Controls, p.At, trialSlot(), func(iv *Interval) { iv.Blocks *= 2 })
			}
			nullCost(h, p.Controls, 0, tc.controls)
			nullCost(h, p.Targets, 0, tc.target)
			t.Logf("raw target=%d%% controls=%d%%", tc.target-100, tc.controls-100)
			got := nullScheduled(t, p, h)
			switch tc.name {
			case "exact_absolute_gain", "common_shift_with_gain":
				nullPositive(t, got, verify.OutcomeImproved)
			case "common_shift":
				nullPositive(t, got, verify.OutcomeNeutral)
			default:
				nullSafe(t, got)
			}
		})
	}
}

// Newly busy target 0 gets 90% cheaper, target 1 gets 30% dearer. With
// frozen 1:3 shares, the aggregate remains 0.25*10 + 0.75*130 = 100.
// Post call shares alone make the same workload appear far cheaper.
func TestWeeklyNullMixedTargets(t *testing.T) {
	for _, multiplier := range []int64{1, 3} {
		p := trialPlacebo(trialSlot())
		h := trialSeries(p, trialSlot(), trialWidth)
		trialEdit(h, p.Targets[:1], trialSlot(), trialSlot().Add(trialWidth),
			func(iv *Interval) {
				iv.Calls, iv.Rows, iv.Blocks, iv.Ms = 300, 300, 3000, 3000
			})
		nullCost(h, p.Targets[1:], 0, 130)
		nullCost(h, p.Controls, 0, 100*multiplier)
		plan := trialChoose(t, h, p)
		trialWantSlot(t, plan, trialSlot(), trialWidth)
		if plan.Weights[p.Targets[0]] != .25 || plan.Weights[p.Targets[1]] != .75 {
			t.Fatalf("historical statement shares changed: %v", plan.Weights)
		}
		got := trialObserve(t, plan, h, assumedMechanism{})
		nullSafe(t, got)
		if multiplier == 1 {
			nullPositive(t, got, verify.OutcomeNeutral)
		}
	}
}
