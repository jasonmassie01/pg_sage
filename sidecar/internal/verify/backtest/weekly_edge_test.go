package backtest

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/verify"
)

// Exercise the scheduled observer with the ordinary replay mask, mechanism and
// paired injection. A refusal on support precedes both measurements. A refusal
// on the direction of an estimated effect preserves the spent look and counts.
func observeWeeklyEdge(t *testing.T, p Placebo, h *Memory, n, reads int) trialPair {
	t.Helper()
	width := time.Duration(n) * FixtureCycle
	plan := trialChoose(t, h, p)
	trialWantSlot(t, plan, trialSlot(), width)
	if !slices.Equal(plan.Previous, []time.Time{nullWeek(3), nullWeek(2), nullWeek(1)}) {
		t.Fatalf("wrong weekly references: %v", plan.Previous)
	}
	proof := &trialProof{p: p, gate: verify.Mechanism{Counted: slices.Clone(p.Targets)}}
	pair := trialObserve(t, plan, h, proof)
	t.Logf("n=%d mechanism_reads=%d pair=%+v", n, proof.calls, pair)
	if pair.Excluded || proof.calls != reads {
		t.Fatalf("want eligible pair and %d mechanism reads, got %d", reads, proof.calls)
	}
	calls := int64(10 * n)
	if len(p.Targets) == 2 {
		calls = int64(40 * n)
		if plan.Weights[p.Targets[0]] != 0.25 || plan.Weights[p.Targets[1]] != 0.75 {
			t.Fatalf("target shares changed: %v", plan.Weights)
		}
	}
	for _, d := range []trialDecision{pair.Null, pair.Injected} {
		want := trialDecision{Outcome: verify.OutcomeInsufficient, Reason: d.Reason,
			Weeks: 3, Delay: trialLead + width}
		if reads == 1 {
			want.Outcome = d.Outcome
			want.Looks, want.Alpha = 1, 0.05
			want.RefCalls, want.PostCalls = 3*calls, calls
			want.RefBuckets, want.PostBuckets = 3*n, n
		}
		if d != want {
			t.Fatalf("wrong measurement support: got %+v want %+v", d, want)
		}
	}
	return pair
}

func checkEdgeRefusal(t *testing.T, d trialDecision, parts ...string) {
	t.Helper()
	if d.Outcome != verify.OutcomeInsufficient {
		t.Fatalf("want withheld credit, got %+v", d)
	}
	for _, part := range parts {
		if !strings.Contains(d.Reason, part) {
			t.Fatalf("reason %q does not identify %q", d.Reason, part)
		}
	}
}

func checkEdgeVerdict(t *testing.T, d trialDecision, outcome, reason string) {
	t.Helper()
	if d.Outcome != outcome || d.Reason != reason {
		t.Fatalf("want outcome=%q reason=%q, got %+v", outcome, reason, d)
	}
}

// Units per call are blocks or tenths of a millisecond. Both start at 100.
// Preserve the original calls and all unrelated counters.
func setEdgeCost(iv *Interval, metric string, price int64) {
	if metric == "blocks" {
		iv.Blocks = price * iv.Calls
	} else {
		iv.Ms = float64(price*iv.Calls) / 10
	}
}

// An isolated mixed reading can differ from its own job by much less than
// the gain or regression bar. A second, steady target must not hide it.
func TestWeeklyEdgeMixed(t *testing.T) {
	for _, tc := range []struct {
		name, metric      string
		last, first, rest int64
	}{
		{"early_gain", "blocks", 97, 70, 70},
		{"late_gain", "blocks", 100, 73, 70},
		{"early_loss", "blocks", 103, 130, 130},
		{"late_loss", "blocks", 100, 127, 130},
		{"early_slowdown", "time", 103, 130, 130},
		{"late_slowdown", "time", 100, 127, 130},
		{"early_faster", "time", 97, 70, 70},
		{"late_faster", "time", 100, 73, 70},
		{"two_changes", "blocks", 90, 89, 79},
	} {
		for _, n := range []int{3, 23} {
			t.Run(fmt.Sprintf("%s_%d", tc.name, n), func(t *testing.T) {
				t.Parallel()
				p := trialPlacebo(trialSlot())
				width := time.Duration(n) * FixtureCycle
				h := trialSeries(p, trialSlot(), width)
				at := trialSlot()
				trialEdit(h, p.Targets, at, at.Add(width), func(iv *Interval) {
					setEdgeCost(iv, tc.metric, tc.rest)
				})
				id := p.Targets[0]
				before := endpointRun(t, h, id, 1, n)
				after := in(h.Intervals(id), at, at.Add(width))
				setEdgeCost(&before[n-1], tc.metric, tc.last)
				setEdgeCost(&after[0], tc.metric, tc.first)
				pair := observeWeeklyEdge(t, p, h, n, 0)
				query := fmt.Sprintf("query %d", id)
				for _, d := range []trialDecision{pair.Null, pair.Injected} {
					checkEdgeRefusal(t, d, query, tc.metric)
				}
			})
		}
	}
}

func TestWeeklyEdgeControlShift(t *testing.T) {
	for _, metric := range []string{"blocks", "time"} {
		for _, week := range []int{1, 0} {
			t.Run(fmt.Sprintf("%s_week_%d", metric, week), func(t *testing.T) {
				t.Parallel()
				p := nullDraw()
				h := trialSeries(p, trialSlot(), trialWidth)
				nullCost(h, p.Targets, 0, 65)
				// The two controls that set the median each move from 100
				// to 94. The mixed reading falls on one side of the gap.
				at := trialSlot()
				if week == 1 {
					at = nullWeek(1).Add(trialWidth - FixtureCycle)
				}
				controls := p.Controls[1:]
				trialEdit(h, controls, trialSlot(), trialSlot().Add(trialWidth),
					func(iv *Interval) { setEdgeCost(iv, metric, 94) })
				trialEdit(h, controls, at, at.Add(FixtureCycle),
					func(iv *Interval) { setEdgeCost(iv, metric, 97) })
				pair := observeWeeklyEdge(t, p, h, 24, 0)
				for _, d := range []trialDecision{pair.Null, pair.Injected} {
					checkEdgeRefusal(t, d, "control", metric)
				}
			})
		}
	}
}

// Job centers are 100 before and either 78 or 124 after. The two closest
// readings can disagree even when neither is exceptional for its noisy job.
// A target-only injection changes the boundary, so judge the two arms apart.
type weeklyEdgeCase struct {
	name, metric                      string
	last, first, center, controlSwing int64
	refuse                            string
}

func (c weeklyEdgeCase) history(t *testing.T, p Placebo) *Memory {
	t.Helper()
	h := trialSeries(p, trialSlot(), trialWidth)
	before := endpointRun(t, h, p.Targets[0], 1, 24)
	after := endpointRun(t, h, p.Targets[0], 0, 24)
	priorSwing, nextSwing := int64(3), int64(3)
	if c.center > 100 {
		priorSwing, nextSwing = -3, -4
	}
	for i := range after {
		sign := int64(1 - 2*(i%2))
		setEdgeCost(&before[i], c.metric, 100+priorSwing*sign)
		setEdgeCost(&after[i], c.metric, c.center+nextSwing*sign)
		if c.metric == "time" {
			setEdgeCost(&after[i], "blocks", 70)
		}
	}
	setEdgeCost(&before[23], c.metric, c.last)
	setEdgeCost(&after[0], c.metric, c.first)
	for _, id := range p.Controls {
		for _, at := range []time.Time{nullWeek(1), trialSlot()} {
			run := in(h.Intervals(id), at, at.Add(trialWidth))
			for i := range run {
				setEdgeCost(&run[i], c.metric, 100+c.controlSwing*int64(1-2*(i%2)))
			}
		}
	}
	return h
}

func TestWeeklyEdgeDirection(t *testing.T) {
	for _, tc := range []weeklyEdgeCase{
		{"flat", "blocks", 88, 88, 78, 3, "target"},
		{"reversed", "blocks", 88, 89, 78, 3, "target"},
		{"adjusted", "blocks", 90, 87, 78, -3, "adjusted"},
		{"noisy_gain", "blocks", 90, 87, 78, 0, ""},
		{"flat_loss", "blocks", 111, 111, 124, -3, "target"},
		{"adjusted_loss", "blocks", 110, 113, 124, 3, "adjusted"},
		{"noisy_loss", "blocks", 110, 113, 124, 0, ""},
		{"flat_time", "time", 111, 111, 124, -3, "target"},
		{"reverse_time", "time", 111, 110, 124, -3, "target"},
		{"adjusted_time", "time", 110, 113, 124, 3, "adjusted"},
		{"noisy_slowdown", "time", 110, 113, 124, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := nullDraw()
			pair := observeWeeklyEdge(t, p, tc.history(t, p), 24, 1)
			switch {
			case tc.refuse != "":
				checkEdgeRefusal(t, pair.Null, "boundary", tc.refuse, tc.metric)
			case tc.metric == "time":
				checkEdgeVerdict(t, pair.Null, verify.OutcomeRegressed,
					verify.ReasonV2TimeGuardrail)
			case tc.center > 100:
				checkEdgeVerdict(t, pair.Null, verify.OutcomeRegressed,
					verify.ReasonV2Regression)
			default:
				checkEdgeVerdict(t, pair.Null, verify.OutcomeImproved, "")
			}
			if tc.metric == "blocks" && tc.center > 100 {
				// A 30% injection on 124 leaves about 87, inside the neutral band.
				checkEdgeVerdict(t, pair.Injected, verify.OutcomeNeutral,
					verify.ReasonV2NoChange)
			} else {
				checkEdgeVerdict(t, pair.Injected, verify.OutcomeImproved, "")
			}
		})
	}
}

// With a common change, only the separately injected gain should count.
// One noisy control must not displace the median of its two steady peers.
// Reverse the post call shares without altering the 40 calls per reading.
func TestWeeklyEdgeNoisyControl(t *testing.T) {
	for _, n := range []int{3, 24} {
		for _, cost := range []int64{70, 49} {
			t.Run(fmt.Sprintf("%d_%d", n, cost), func(t *testing.T) {
				t.Parallel()
				p := trialPlacebo(trialSlot())
				width := time.Duration(n) * FixtureCycle
				h := trialSeries(p, trialSlot(), width)
				at := trialSlot()
				end := at.Add(width)
				trialEdit(h, p.Targets, at, end, func(iv *Interval) {
					iv.Calls = 40 - iv.Calls
					iv.Rows, iv.Ms = iv.Calls, float64(10*iv.Calls)
					setEdgeCost(iv, "blocks", cost)
				})
				trialEdit(h, p.Controls, at, end, func(iv *Interval) {
					setEdgeCost(iv, "blocks", 70)
				})
				noisy := h.Intervals(p.Controls[0])
				for _, start := range []time.Time{nullWeek(1), at} {
					run := in(noisy, start, start.Add(width))
					for i := range run {
						run[i].Blocks *= int64(1 + 8*(i%2))
						run[i].Ms *= float64(1 + 8*((i+1)%2))
					}
				}
				pair := observeWeeklyEdge(t, p, h, n, 1)
				if cost == 70 {
					checkEdgeVerdict(t, pair.Null, verify.OutcomeNeutral,
						verify.ReasonV2NoChange)
				} else {
					checkEdgeVerdict(t, pair.Null, verify.OutcomeImproved, "")
				}
				checkEdgeVerdict(t, pair.Injected, verify.OutcomeImproved, "")
			})
		}
	}
}

// A later change can have exactly the same first cycle totals as a sustained
// gain. The comparison describes observed work and cannot identify call order.
func TestWeeklyEdgeIndistinguishable(t *testing.T) {
	p := nullDraw()
	width := 3 * FixtureCycle
	observe := func(prices []int64) trialPair {
		h := trialSeries(p, trialSlot(), width)
		run := endpointRun(t, h, p.Targets[0], 0, 3)
		for i := range run {
			run[i].Blocks, run[i].Ms = 720, 72
		}
		first := &run[0]
		first.Blocks = 0
		for _, price := range prices {
			first.Blocks += price
		}
		first.Ms = float64(first.Blocks) / 10
		if int64(len(prices)) != first.Calls || first.Blocks != 720 || first.Ms != 72 {
			t.Fatalf("unexpected first reading for %v: %+v", prices, first)
		}
		return observeWeeklyEdge(t, p, h, 3, 1)
	}
	step := observe([]int64{72, 72, 72, 72, 72, 72, 72, 72, 72, 72})
	later := observe([]int64{100, 100, 65, 65, 65, 65, 65, 65, 65, 65})
	if step != later {
		t.Fatalf("identical readings gave different verdicts: %+v vs %+v", step, later)
	}
	checkEdgeVerdict(t, step.Null, verify.OutcomeImproved, "")
	checkEdgeVerdict(t, step.Injected, verify.OutcomeImproved, "")
}

// Both targets ended the prior job at 88. Only the 1:3 frozen shares can
// distinguish the two boundaries. Equal shares always tie. Using the new
// 3:1 call mix reverses both answers. The whole-job gain holds in both.
func TestWeeklyEdgeFrozenShares(t *testing.T) {
	for _, first := range []int64{87, 89} {
		t.Run(fmt.Sprint(first), func(t *testing.T) {
			t.Parallel()
			p := trialPlacebo(trialSlot())
			c := weeklyEdgeCase{metric: "blocks", last: 88, first: first, center: 78}
			h := c.history(t, p)
			for _, at := range []time.Time{nullWeek(1), trialSlot()} {
				end := at.Add(trialWidth)
				a := in(h.Intervals(p.Targets[0]), at, end)
				b := in(h.Intervals(p.Targets[1]), at, end)
				for i := range a {
					cost := a[i].Blocks / a[i].Calls
					if at == trialSlot() {
						a[i].Calls, a[i].Rows, a[i].Ms = 30, 30, 300
						b[i].Calls, b[i].Rows, b[i].Ms = 10, 10, 100
						setEdgeCost(&a[i], "blocks", cost)
					}
					setEdgeCost(&b[i], "blocks", cost)
				}
				if at == trialSlot() {
					setEdgeCost(&b[0], "blocks", 176-first)
				}
			}
			pair := observeWeeklyEdge(t, p, h, 24, 1)
			if first == 87 {
				checkEdgeRefusal(t, pair.Null, "boundary", "target", "blocks")
			} else {
				checkEdgeVerdict(t, pair.Null, verify.OutcomeImproved, "")
			}
			checkEdgeVerdict(t, pair.Injected, verify.OutcomeImproved, "")
		})
	}
}
