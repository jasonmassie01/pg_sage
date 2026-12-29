package backtest

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/verify"
)

// Exercise only the offline observation boundary. There is no database operation
// or persistent watch transition here. The real replay and Memory supply the
// counters. Only the independent mechanism evidence is supplied by a test double.
// Nil sources and empty target lists stop before this stage in TestShadowInvalid.
type weeklySupportJob struct {
	n                 int
	metric            string
	next, old, recent int64
}

func supportReadings(t *testing.T, h *Memory, id int64, week, n int) []Interval {
	t.Helper()
	at := nullWeek(week)
	run := in(h.Intervals(id), at, at.Add(time.Duration(n)*FixtureCycle))
	if len(run) != n {
		t.Fatalf("query %d week %d has %d readings, want %d", id, week, len(run), n)
	}
	return run
}

// Odd sizes leave balanced pairs on each side after reserving the reading
// nearest the gap. Older jobs also have a centered final reading.
func (j weeklySupportJob) fill(t *testing.T, h *Memory, id, scale int64) {
	t.Helper()
	for week := 3; week >= 0; week-- {
		run := supportReadings(t, h, id, week, j.n)
		center, swing, edge := int64(100), j.old, j.n-1
		if week <= 1 {
			swing = j.recent
		}
		if week == 0 {
			center, edge = j.next, 0
		}
		for i := range run {
			price := center
			if i != edge {
				price += swing * int64(1-2*(i%2))
			}
			setEdgeCost(&run[i], j.metric, scale*price)
		}
	}
}

// One fifth of the calls used the other job's price. The step across the
// gap still has the intended sign. Only this one interval differs from its twin.
func (j weeklySupportJob) mix(t *testing.T, h *Memory, id, scale int64, week int) {
	t.Helper()
	run := supportReadings(t, h, id, week, j.n)
	at, own, other := 0, j.next, int64(100)
	if week == 1 {
		at, own, other = j.n-1, other, own
	}
	if run[at].Calls%5 != 0 || (4*own+other)%5 != 0 {
		t.Fatalf("nonintegral mixture for %+v at %+v", j, run[at])
	}
	setEdgeCost(&run[at], j.metric, scale*(4*own+other)/5)
}

func supportRefusal(t *testing.T, pair trialPair, source, metric string, week int) {
	t.Helper()
	side := []string{"first new", "last prior"}[week]
	for _, d := range []trialDecision{pair.Null, pair.Injected} {
		checkEdgeRefusal(t, d, source, metric, side)
	}
	if pair.Null != pair.Injected {
		t.Fatalf("structural diagnosis changed across arms: %+v", pair)
	}
}

func supportGain(t *testing.T, pair trialPair) {
	t.Helper()
	checkEdgeVerdict(t, pair.Null, verify.OutcomeImproved, "")
	checkEdgeVerdict(t, pair.Injected, verify.OutcomeImproved, "")
}

func TestWeeklySupportUnilateral(t *testing.T) {
	for _, tc := range []struct {
		name string
		job  weeklySupportJob
	}{
		{"gain", weeklySupportJob{21, "blocks", 70, 0, 2}},
		{"loss", weeklySupportJob{21, "blocks", 130, 0, 2}},
		{"faster", weeklySupportJob{21, "time", 70, 0, 2}},
		{"slower", weeklySupportJob{21, "time", 130, 0, 2}},
		{"older_gain", weeklySupportJob{21, "blocks", 70, 4, 0}},
		{"older_loss", weeklySupportJob{21, "blocks", 130, 4, 0}},
		{"older_faster", weeklySupportJob{21, "time", 70, 4, 0}},
		{"older_slower", weeklySupportJob{21, "time", 130, 4, 0}},
		{"minimum", weeklySupportJob{3, "blocks", 70, 0, 2}},
	} {
		for _, week := range []int{-1, 1, 0} {
			t.Run(fmt.Sprintf("%s/offset_%d", tc.name, week), func(t *testing.T) {
				j := tc.job
				p := nullDraw()
				h := trialSeries(p, trialSlot(), time.Duration(j.n)*FixtureCycle)
				id := p.Targets[0]
				if j.metric == "time" {
					nullCost(h, p.Targets, 0, 70)
				}
				j.fill(t, h, id, 1)
				if week < 0 {
					j.aligned(t, observeWeeklyEdge(t, p, h, j.n, 1))
					return
				}
				j.mix(t, h, id, 1, week)
				got := observeWeeklyEdge(t, p, h, j.n, 0)
				supportRefusal(t, got, fmt.Sprintf("query %d", id), j.metric, week)
			})
		}
	}
}

func (j weeklySupportJob) aligned(t *testing.T, got trialPair) {
	t.Helper()
	switch {
	case j.next < 100:
		supportGain(t, got)
	case j.metric == "time":
		checkEdgeVerdict(t, got.Null, verify.OutcomeRegressed, verify.ReasonV2TimeGuardrail)
		checkEdgeVerdict(t, got.Injected, verify.OutcomeImproved, "")
	default:
		checkEdgeVerdict(t, got.Null, verify.OutcomeRegressed, verify.ReasonV2Regression)
		// A 30% injection at 130 leaves 91, within the neutral band.
		checkEdgeVerdict(t, got.Injected, verify.OutcomeNeutral, verify.ReasonV2NoChange)
	}
}

// The expensive and cheap controls move together. Their steady peer is always
// the median in absolute units. On relative costs, the moving pair sets it.
func TestWeeklySupportControls(t *testing.T) {
	for _, metric := range []string{"blocks", "time"} {
		for _, kind := range []string{"aligned", "minority", "prior", "next"} {
			t.Run(metric+"/"+kind, func(t *testing.T) {
				p := nullDraw()
				j := weeklySupportJob{21, metric, 80, 0, 2}
				h := trialSeries(p, trialSlot(), time.Duration(j.n)*FixtureCycle)
				nullCost(h, p.Targets, 0, 55)
				// Match the moving controls' central time per call.
				if metric == "time" {
					trialEdit(h, p.Targets, trialSlot(), trialSlot().Add(trialWidth),
						func(iv *Interval) { setEdgeCost(iv, metric, 80) })
				}
				steady := weeklySupportJob{j.n, metric, 100, 0, 0}
				steady.fill(t, h, p.Controls[1], 20)
				j.fill(t, h, p.Controls[0], 1)
				if kind == "minority" {
					steady.fill(t, h, p.Controls[2], 400)
					j.mix(t, h, p.Controls[0], 1, 0)
				} else {
					j.fill(t, h, p.Controls[2], 400)
				}
				if kind == "aligned" || kind == "minority" {
					supportGain(t, observeWeeklyEdge(t, p, h, j.n, 1))
					return
				}
				week := 0
				if kind == "prior" {
					week = 1
				}
				j.mix(t, h, p.Controls[0], 1, week)
				j.mix(t, h, p.Controls[2], 400, week)
				got := observeWeeklyEdge(t, p, h, j.n, 0)
				supportRefusal(t, got, "control median", metric, week)
			})
		}
	}
}

// A prior departure on one stream and a later departure on another are
// separate witnesses. Pooling the streams can turn them into a double anomaly.
func TestWeeklySupportIndependentStreams(t *testing.T) {
	for _, kind := range []string{"aligned", "minor", "major", "two_ids", "two_metrics"} {
		t.Run(kind, func(t *testing.T) {
			p := trialPlacebo(trialSlot())
			p.Targets = []int64{3109, -802}
			low, high := p.Targets[0], p.Targets[1]
			b := weeklySupportJob{21, "blocks", 70, 0, 2}
			m := weeklySupportJob{21, "time", 70, 0, 2}
			h := trialSeries(p, trialSlot(), time.Duration(b.n)*FixtureCycle)
			b.fill(t, h, low, 1)
			b.fill(t, h, high, 1)
			m.fill(t, h, low, 1)
			if kind == "aligned" {
				supportGain(t, observeWeeklyEdge(t, p, h, b.n, 1))
				return
			}
			if kind != "major" {
				b.mix(t, h, low, 1, 1)
			}
			if kind == "major" || kind == "two_ids" {
				b.mix(t, h, high, 1, 0)
			}
			if kind == "two_metrics" {
				m.mix(t, h, low, 1, 0)
			}
			got := observeWeeklyEdge(t, p, h, b.n, 0)
			// Either genuine witness can be reported first.
			if strings.Contains(got.Null.Reason, "last prior") && kind != "major" {
				supportRefusal(t, got, fmt.Sprintf("query %d", low), b.metric, 1)
			} else if kind == "two_metrics" {
				supportRefusal(t, got, fmt.Sprintf("query %d", low), m.metric, 0)
			} else if kind == "two_ids" || kind == "major" {
				supportRefusal(t, got, fmt.Sprintf("query %d", high), b.metric, 0)
			} else {
				t.Fatalf("lost the low-share prior departure: %+v", got)
			}
		})
	}
}

// The first and last readings can have different call counts at the same
// price. Preserve weekly volume and change the units of the entire stream.
func TestWeeklySupportUnitsAndCalls(t *testing.T) {
	for _, kind := range []string{"flat", "unchanged", "aligned", "prior", "next"} {
		t.Run(kind, func(t *testing.T) {
			p := nullDraw()
			id := p.Targets[0]
			j := weeklySupportJob{21, "blocks", 70, 2, 2}
			if kind == "flat" || kind == "unchanged" {
				j.next = 100
			}
			if kind == "flat" {
				j.old, j.recent = 0, 0
			}
			var original trialPair
			for _, scale := range []int64{1, 1_000_000} {
				h := trialSeries(p, trialSlot(), time.Duration(j.n)*FixtureCycle)
				j.fill(t, h, id, scale)
				for k := range 4 {
					run := supportReadings(t, h, id, k, j.n)
					for i, calls := range []int64{5, 15} {
						iv := &run[i*(j.n-1)]
						cost := iv.Blocks / iv.Calls
						iv.Calls, iv.Rows, iv.Ms = calls, calls, float64(10*calls)
						setEdgeCost(iv, j.metric, cost)
					}
				}
				got := j.checkVolume(t, p, h, scale, kind)
				if scale != 1 && got != original {
					t.Fatalf("units changed the result: %+v vs %+v", original, got)
				}
				original = got
			}
		})
	}
}

func (j weeklySupportJob) checkVolume(t *testing.T, p Placebo, h *Memory,
	scale int64, kind string) trialPair {
	t.Helper()
	id := p.Targets[0]
	if kind == "prior" || kind == "next" {
		week := 0
		if kind == "prior" {
			week = 1
		}
		j.mix(t, h, id, scale, week)
		got := observeWeeklyEdge(t, p, h, j.n, 0)
		supportRefusal(t, got, fmt.Sprintf("query %d", id), j.metric, week)
		return got
	}
	got := observeWeeklyEdge(t, p, h, j.n, 1)
	if kind == "aligned" {
		supportGain(t, got)
	} else {
		checkEdgeVerdict(t, got.Null, verify.OutcomeNeutral, verify.ReasonV2NoChange)
		checkEdgeVerdict(t, got.Injected, verify.OutcomeImproved, "")
	}
	return got
}

// Four symmetric excursions among 21 older readings have standardized
// magnitude sqrt(21/4). The new interior has deviation 2. A departure of
// 4 is a local record but fits the earlier shape. A departure of 6 does not.
func TestWeeklySupportHistoricalShape(t *testing.T) {
	for _, price := range []int64{68, 72, 74, 76} {
		t.Run(fmt.Sprint(price), func(t *testing.T) {
			p := nullDraw()
			id := p.Targets[0]
			j := weeklySupportJob{21, "blocks", 70, 0, 2}
			h := trialSeries(p, trialSlot(), time.Duration(j.n)*FixtureCycle)
			j.fill(t, h, id, 1)
			for _, k := range []int{2, 3} {
				old := supportReadings(t, h, id, k, j.n)
				for i, amount := range []int64{96, 104, 96, 104} {
					setEdgeCost(&old[i], j.metric, amount)
				}
			}
			post := supportReadings(t, h, id, 0, j.n)
			setEdgeCost(&post[0], j.metric, price)
			if price == 76 {
				got := observeWeeklyEdge(t, p, h, j.n, 0)
				supportRefusal(t, got, fmt.Sprintf("query %d", id), j.metric, 0)
				return
			}
			supportGain(t, observeWeeklyEdge(t, p, h, j.n, 1))
		})
	}
}

// An exact recent plateau stays exact even after noisier jobs. The two
// deltas round to zero and to one millionth of a percentage point.
func TestWeeklySupportPrecision(t *testing.T) {
	for _, week := range []int{1, 0} {
		for _, delta := range []float64{4e-9, 1e-8} {
			t.Run(fmt.Sprintf("week_%d/%g", week, delta), func(t *testing.T) {
				p := nullDraw()
				id := p.Targets[0]
				j := weeklySupportJob{21, "time", 70, 4, 0}
				h := trialSeries(p, trialSlot(), time.Duration(j.n)*FixtureCycle)
				nullCost(h, p.Targets, 0, 70)
				j.fill(t, h, id, 1)
				run := supportReadings(t, h, id, week, j.n)
				if week == 1 {
					run[j.n-1].Ms *= 1 - delta
				} else {
					run[0].Ms *= 1 + delta
				}
				if delta == 4e-9 {
					supportGain(t, observeWeeklyEdge(t, p, h, j.n, 1))
					return
				}
				got := observeWeeklyEdge(t, p, h, j.n, 0)
				supportRefusal(t, got, fmt.Sprintf("query %d", id), j.metric, week)
			})
		}
	}
}

// Older jobs are flat. The two most recent interiors are balanced, so
// their observed endpoints are also their exact support limits. A record
// outside the opposite side is unexplained even if it enlarges the gain.
func TestWeeklySupportRangeBoundary(t *testing.T) {
	for _, week := range []int{1, 0} {
		for _, sign := range []int64{-1, 1} {
			for _, delta := range []float64{0, 1e-8} {
				name := fmt.Sprintf("week_%d/sign_%d/%g", week, sign, delta)
				t.Run(name, func(t *testing.T) {
					p := nullDraw()
					id := p.Targets[0]
					j := weeklySupportJob{21, "time", 70, 0, 2}
					h := trialSeries(p, trialSlot(), time.Duration(j.n)*FixtureCycle)
					nullCost(h, p.Targets, 0, 70)
					j.fill(t, h, id, 1)
					run := supportReadings(t, h, id, week, j.n)
					index, center := 0, j.next
					if week == 1 {
						index, center = j.n-1, 100
					}
					setEdgeCost(&run[index], j.metric, center+2*sign)
					run[index].Ms *= 1 + float64(sign)*delta
					if delta == 0 {
						supportGain(t, observeWeeklyEdge(t, p, h, j.n, 1))
						return
					}
					got := observeWeeklyEdge(t, p, h, j.n, 0)
					supportRefusal(t, got, fmt.Sprintf("query %d", id), j.metric, week)
				})
			}
		}
	}
}

// The invalid interior is on a different query from the mixed edge. The
// earlier support barrier still owns the failure and leaves both arms unspent.
func TestWeeklySupportInvalid(t *testing.T) {
	for _, tc := range []struct {
		name   string
		edit   func(*Interval)
		reason string
	}{
		{"nan", func(iv *Interval) { iv.Ms = math.NaN() }, "invalid counter history"},
		{"infinite", func(iv *Interval) { iv.Ms = math.Inf(1) }, "invalid counter history"},
		{"negative", func(iv *Interval) { iv.Blocks = -1 }, "invalid counter history"},
		{"late", func(iv *Interval) { iv.To = iv.To.Add(1) }, "invalid counter history"},
		{"no_time", func(iv *Interval) { iv.Ms = 0 }, "incomplete target or control"},
		{"idle", trialIdle, "incomplete target or control"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := nullDraw()
			j := weeklySupportJob{21, "blocks", 70, 0, 2}
			h := trialSeries(p, trialSlot(), time.Duration(j.n)*FixtureCycle)
			j.fill(t, h, p.Targets[0], 1)
			j.mix(t, h, p.Targets[0], 1, 0)
			ctrl := supportReadings(t, h, p.Controls[0], 0, j.n)
			tc.edit(&ctrl[j.n/2])
			got := observeWeeklyEdge(t, p, h, j.n, 0)
			checkEdgeRefusal(t, got.Null, tc.reason)
			checkEdgeRefusal(t, got.Injected, tc.reason)
		})
	}
}

func TestWeeklySupportReaders(t *testing.T) {
	p := nullDraw()
	j := weeklySupportJob{21, "blocks", 70, 4, 2}
	width := time.Duration(j.n) * FixtureCycle
	h := trialSeries(p, trialSlot(), width)
	j.fill(t, h, p.Targets[0], 1)
	plan := trialChoose(t, h, p)
	trialWantSlot(t, plan, trialSlot(), width)
	cause := errors.New("weekly evidence interrupted")
	fault := &trialProof{p: p, err: cause}
	got, err := plan.Observe(context.Background(), h, fault)
	if !errors.Is(err, cause) || fault.calls != 1 || got != (trialPair{}) {
		t.Fatalf("failed proof: reads=%d returned %+v, err=%v", fault.calls, got, err)
	}
	want := observeWeeklyEdge(t, p, h, j.n, 1)
	supportGain(t, want)
	for i := range 2 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			proof := &trialProof{p: p, gate: verify.Mechanism{Counted: p.Targets}}
			pair := trialObserve(t, plan, h, proof)
			if pair != want || proof.calls != 1 {
				t.Fatalf("shared forecast: reads=%d got %+v want %+v", proof.calls, pair, want)
			}
		})
	}
}
