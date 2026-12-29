package backtest

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/verify"
)

// A job changed in the previous week. The following run is already at
// that final level throughout. A transition can have intermediate readings.
// A large difference between earlier weeks is not noise during one run.
func TestWeeklyTransitionAcrossRuns(t *testing.T) {
	for _, tc := range []struct {
		kind string
		n    int
	}{
		{"blocks", 23}, {"blocks", 24}, {"blocks", 25},
		{"time", 23}, {"time", 24}, {"time", 25},
		{"wide", 24}, {"ramp", 24}, {"later", 24},
		{"clean", 23}, {"clean", 24}, {"stable_wide", 24},
	} {
		t.Run(fmt.Sprintf("%s_%d", tc.kind, tc.n), func(t *testing.T) {
			t.Parallel()
			width := time.Duration(tc.n) * FixtureCycle
			p := nullDraw()
			h := trialSeries(p, trialSlot(), width)
			for k := 3; k >= 0; k-- {
				job := in(h.Intervals(p.Targets[0]), nullWeek(k), nullWeek(k).Add(width))
				if len(job) != tc.n {
					t.Fatalf("wrong job width in week %d: %d", k, len(job))
				}
				setWeeklyShift(job, k, tc.kind)
				t.Logf("week=%d first=%+v last=%+v", k, job[0], job[len(job)-1])
			}
			plan := trialChoose(t, h, p)
			trialWantSlot(t, plan, trialSlot(), width)
			if tc.kind == "clean" || tc.kind == "stable_wide" {
				got := trialObserve(t, plan, h, assumedMechanism{})
				checkWeeklyGain(t, got, tc.n)
				return
			}
			unusableWeeklyEvidence(t, p, h, plan)
		})
	}
}

func setWeeklyShift(job []Interval, k int, kind string) {
	for i := range job {
		cost := int64(100)
		switch {
		case k >= 2 && (kind == "wide" || kind == "stable_wide"):
			cost = int64(k-1) * 200
		case k == 0 && kind != "later":
			cost = 60
		case k == 1 && kind == "wide" && i >= len(job)/2:
			cost = 60
		case k == 1 && kind == "ramp":
			cost = max(60, min(100, 100-5*int64(i-8)))
		case k == 1 && (kind == "time" || kind == "blocks") || k == 0 && kind == "later":
			switch {
			case i >= len(job)-11:
				cost = 60
			case i >= 11:
				cost = 80
			}
		}
		if kind == "time" {
			ms := map[int64]float64{100: 10, 80: 20, 60: 40}
			job[i].Ms = ms[cost] * float64(job[i].Calls)
		} else {
			job[i].Blocks = cost * job[i].Calls
		}
	}
}

func checkWeeklyGain(t *testing.T, got trialPair, n int) {
	t.Helper()
	if got.Excluded {
		t.Fatalf("a clean sustained gain was excluded: %+v", got)
	}
	for _, d := range []trialDecision{got.Null, got.Injected} {
		if d.Outcome != verify.OutcomeImproved || d.RefBuckets != 3*n || d.PostBuckets != n ||
			d.RefCalls != int64(30*n) || d.PostCalls != int64(10*n) {
			t.Fatalf("want both gains on %d measured intervals, got %+v", n, d)
		}
		trialMeasured(t, d, trialLead+time.Duration(n)*FixtureCycle)
	}
}

func unusableWeeklyEvidence(t *testing.T, p Placebo, h *Memory, plan trialPlan) {
	t.Helper()
	proof := &trialProof{p: p, gate: verify.Mechanism{Counted: slices.Clone(p.Targets)}}
	got := trialObserve(t, plan, h, proof)
	t.Logf("pair=%+v mechanism_reads=%d", got, proof.calls)
	trialAbstention(t, got)
	if proof.calls != 0 || got.Null.Looks != 0 || got.Injected.Looks != 0 {
		t.Fatal("inconsistent observations reached mechanism or statistical comparison")
	}
}

// Only the exact starting boundary establishes the first full interval.
// Reorder nothing, keep all its bucket labels, values and generation intact.
func TestWeeklyTransitionFirstEnd(t *testing.T) {
	for _, kind := range []string{"missing", "duplicate", "between", "before", "after"} {
		t.Run(kind, func(t *testing.T) {
			p := nullDraw()
			h := trialSeries(p, trialSlot(), trialWidth)
			nullCost(h, p.Targets, 0, 60)
			id := p.Controls[0]
			left := nullWeek(3).Add(-FixtureCycle)
			at := cycleAt(t, h, id, left)
			switch kind {
			case "missing":
				h.ivs[id] = slices.Delete(h.ivs[id], at, at+1)
			case "duplicate":
				h.ivs[id] = slices.Insert(h.ivs[id], at, Interval{To: left})
			case "between":
				h.ivs[id] = slices.Insert(h.ivs[id], at+1, Interval{To: left.Add(time.Minute)})
			case "before":
				h.ivs[id] = slices.Insert(h.ivs[id], at, Interval{To: left.Add(-1)})
			case "after":
				end := trialSlot().Add(trialWidth)
				h.ivs[id] = slices.Insert(h.ivs[id], cycleAt(t, h, id, end), Interval{To: end})
			}
			plan := trialChoose(t, h, p)
			trialWantSlot(t, plan, trialSlot(), trialWidth)
			if kind == "before" || kind == "after" {
				checkWeeklyGain(t, trialObserve(t, plan, h, assumedMechanism{}), 24)
				return
			}
			unusableWeeklyEvidence(t, p, h, plan)
		})
	}
}
