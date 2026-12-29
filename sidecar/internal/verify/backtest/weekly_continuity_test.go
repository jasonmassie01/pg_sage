package backtest

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/verify"
)

// Last week's final readings already showed this week's level. No change
// occurred at the action or the subsequent recurrence. Use both directions
// and distinct break locations, including the symmetric split.
func TestWeeklyContinuityAlreadyChanged(t *testing.T) {
	for _, blocks := range []int64{60, 160} {
		for _, cut := range []int{8, 12, 16} {
			t.Run(fmt.Sprintf("%d_after_%d", blocks, cut), func(t *testing.T) {
				p := nullDraw()
				h := trialSeries(p, trialSlot(), trialWidth)
				start := nullWeek(1).Add(time.Duration(cut) * FixtureCycle)
				trialEdit(h, p.Targets, start, nullWeek(1).Add(trialWidth),
					func(iv *Interval) { iv.Blocks = blocks * iv.Calls })
				nullCost(h, p.Targets, 0, blocks)
				if !start.Before(p.At) {
					t.Fatal("the level changed too late to test a prior shift")
				}
				checkSlotCosts(t, h, p.Targets[0], 1, cut, blocks)
				checkSlotCosts(t, h, p.Targets[0], 0, 0, blocks)
				got := nullScheduled(t, p, h)
				trialAbstention(t, got)
			})
		}
	}
}

func checkSlotCosts(t *testing.T, h *Memory, id int64, week, cut int, blocks int64) {
	t.Helper()
	start := nullWeek(week)
	slot := in(h.Intervals(id), start, start.Add(trialWidth))
	if len(slot) != 24 {
		t.Fatalf("expected 24 observations in week %d, got %d", week, len(slot))
	}
	for i, iv := range slot {
		want := int64(100)
		if i >= cut {
			want = blocks
		}
		if iv.Calls != 10 || iv.Blocks != want*10 || iv.Ms != 100 {
			t.Fatalf("week %d reading %d, want %d blocks/call: %+v", week, i, want, iv)
		}
	}
}

// A step after the action, uniform over the whole next job, is different
// from one partway through that job. The latter has an unaccounted cause.
func TestWeeklyContinuityTiming(t *testing.T) {
	for _, name := range []string{"prior", "post", "controls", "full", "gain", "steady"} {
		t.Run(name, func(t *testing.T) {
			p := nullDraw()
			h := trialSeries(p, trialSlot(), trialWidth)
			switch name {
			case "prior":
				timeShift(h, p.Targets, 1, time.Hour)
				timeShift(h, p.Targets, 0, 0)
			case "post":
				timeShift(h, p.Targets, 0, time.Hour)
			case "controls":
				timeShift(h, p.Controls, 0, time.Hour)
			case "full":
				timeShift(h, p.Targets, 0, 0)
			case "gain":
				nullCost(h, p.Targets, 0, 60)
			}
			got := nullScheduled(t, p, h)
			switch name {
			case "steady":
				nullPositive(t, got, verify.OutcomeNeutral)
			case "gain":
				nullPositive(t, got, verify.OutcomeImproved)
			case "full":
				for _, d := range []trialDecision{got.Null, got.Injected} {
					if d.Outcome != verify.OutcomeRegressed ||
						d.Reason != verify.ReasonV2TimeGuardrail {
						t.Fatalf("missed a sustained fourfold slowdown: %+v", d)
					}
					trialMeasured(t, d, trialLead+trialWidth)
				}
			default:
				trialAbstention(t, got)
			}
		})
	}
}

func timeShift(h *Memory, ids []int64, week int, offset time.Duration) {
	start := nullWeek(week)
	trialEdit(h, ids, start.Add(offset), start.Add(trialWidth),
		func(iv *Interval) { iv.Ms *= 4 })
}

// A bucket can hide duplicated end times or an irregular collection
// interval. Show the ambiguity using the ordinary reader itself.
func TestWeeklyContinuityEndLabels(t *testing.T) {
	for _, name := range []string{
		"duplicate", "late", "early", "gap", "control", "earlier", "zero_extra",
	} {
		t.Run(name, func(t *testing.T) {
			p := nullDraw()
			source := trialSeries(p, trialSlot(), trialWidth)
			plan := trialChoose(t, source, p)
			trialWantSlot(t, plan, trialSlot(), trialWidth)
			valid, damaged := rawLabelPair(t, p, name)
			checkSameBuckets(t, p, valid, damaged)
			want := trialObserve(t, plan, valid, assumedMechanism{})
			nullPositive(t, want, verify.OutcomeImproved)
			proof := &trialProof{p: p, gate: verify.Mechanism{Counted: p.Targets}}
			got := trialObserve(t, plan, damaged, proof)
			t.Logf("valid=%+v damaged=%+v", want, got)
			trialAbstention(t, got)
			if got.Null.Looks+got.Injected.Looks != 0 || proof.calls != 0 {
				t.Fatalf("incomplete input reached attribution or proof: calls=%d", proof.calls)
			}
		})
	}
}

func rawLabelPair(t *testing.T, p Placebo, name string) (*Memory, *Memory) {
	t.Helper()
	control := trialSeries(p, trialSlot(), trialWidth)
	nullCost(control, p.Targets, 0, 70)
	bad := trialSeries(p, trialSlot(), trialWidth)
	nullCost(bad, p.Targets, 0, 70)
	id, at := p.Targets[0], trialSlot()
	switch name {
	case "duplicate":
		for i := range 24 {
			end := at.Add(time.Duration(i) * FixtureCycle)
			iv := &in(control.ivs[id], end, end.Add(FixtureCycle))[0]
			iv.Calls, iv.Blocks, iv.Rows, iv.Ms = 20, 1400, 20, 200
			other := &in(bad.ivs[id], end, end.Add(FixtureCycle))[0]
			other.Blocks = 1000
			bad.ivs[id] = slices.Insert(bad.ivs[id], cycleAt(t, bad, id, end),
				Interval{To: end, Calls: 10, Blocks: 400, Rows: 10, Ms: 100})
		}
		return control, bad
	case "gap":
		at = p.At.Add(time.Hour)
	case "control":
		id = p.Controls[0]
	case "earlier":
		at = nullWeek(2)
	case "zero_extra":
		bad.ivs[id] = slices.Insert(bad.ivs[id], cycleAt(t, bad, id, at), Interval{To: at})
		return control, bad
	}
	i := cycleAt(t, bad, id, at)
	offset := 4 * time.Minute
	if name == "early" {
		// An extra end just before the nominal end still lands in its
		// predecessor's bucket. That bucket's original delta is untouched.
		bad.ivs[id] = slices.Insert(bad.ivs[id], i, Interval{To: at.Add(-time.Nanosecond)})
	} else {
		bad.ivs[id][i].To = at.Add(offset)
	}
	return control, bad
}

func cycleAt(t *testing.T, h *Memory, id int64, at time.Time) int {
	t.Helper()
	i := slices.IndexFunc(h.ivs[id], func(iv Interval) bool { return iv.To.Equal(at) })
	if i < 0 {
		t.Fatalf("no fixture cycle at %v for %d", at, id)
	}
	return i
}

func checkSameBuckets(t *testing.T, p Placebo, a, b *Memory) {
	t.Helper()
	read := func(h *Memory) verify.Series {
		w, err := h.Window(context.Background(), idsOf(p), nullWeek(3),
			trialSlot().Add(trialWidth), FixtureCycle)
		if err != nil || w.EpochBreak {
			t.Fatalf("unexpected reset or read failure: %+v, %v", w.EpochBreak, err)
		}
		return w.Series
	}
	x, y := read(a), read(b)
	for _, id := range idsOf(p) {
		if len(x[id]) == 0 || !slices.Equal(x[id], y[id]) {
			t.Fatalf("normalized readings already distinguish the two cases for %d", id)
		}
	}
}

// A reader limited to aggregated windows cannot resolve this ambiguity.
// Test concurrent reads of the same immutable plan and source as a control.
func TestWeeklyContinuitySource(t *testing.T) {
	p := nullDraw()
	h := trialSeries(p, trialSlot(), trialWidth)
	plan := trialChoose(t, h, p)
	trialWantSlot(t, plan, trialSlot(), trialWidth)
	for i := range 2 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			got := trialObserve(t, plan, struct{ History }{h}, assumedMechanism{})
			trialAbstention(t, got)
			if got.Null.Looks != 0 || got.Injected.Looks != 0 {
				t.Fatal("spent a look without original interval evidence")
			}
			nullPositive(t, trialObserve(t, plan, h, assumedMechanism{}), verify.OutcomeNeutral)
		})
	}
}
