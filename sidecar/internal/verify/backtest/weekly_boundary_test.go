package backtest

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/verify"
)

// The end labels run from 11:15 through 13:10 UTC. In particular, a 13:30
// action already has a full job and an idle 13:15 reading in its history.
// Keep the histories read-only once built, including across the hour fence.
func boundaryHistory(t *testing.T, slot time.Time, current, next int64) *Memory {
	t.Helper()
	p := trialPlacebo(slot)
	h := trialSeries(p, slot, trialWidth)
	for i, cost := range []int64{100, 100, 100, current, next} {
		at := slot.Add(time.Duration(i-3) * trialWeek)
		end := at.Add(trialWidth)
		if i >= 3 {
			trialEdit(h, p.Targets, at, end, func(iv *Interval) {
				iv.Blocks = cost * iv.Calls
			})
		}
		for j, id := range p.Targets {
			bs := in(h.Intervals(id), at, end.Add(FixtureCycle))
			if len(bs) != 25 || bs[24] != (Interval{To: end}) {
				t.Fatalf("expected a complete job followed by silence for %d at %s", id, at)
			}
			n := int64(10 + 20*j)
			for k, b := range bs[:24] {
				want := Interval{To: at.Add(time.Duration(k) * FixtureCycle),
					Calls: n, Rows: n, Blocks: cost * n, Ms: float64(10 * n)}
				if b != want {
					t.Fatalf("cycle %d for %d at %s: got %+v, want %+v", k, id, at, b, want)
				}
			}
		}
	}
	return h
}

// The latest job and next week's job cost exactly the same. Moving the
// action across a UTC hour boundary must not turn this into a new effect.
// The split case already shows the changed level before the action as well.
func TestWeeklyBoundaryPastChange(t *testing.T) {
	slot := trialSlot().Add(15 * time.Minute)
	for _, cost := range []int64{80, 116} {
		h := boundaryHistory(t, slot, cost, cost)
		for _, tc := range []struct {
			name   string
			offset time.Duration
		}{
			{"split_1230", 75 * time.Minute},
			{"first_idle_1315", trialWidth},
			{"complete_1330", trialWidth + 15*time.Minute},
			{"before_1400", trialWidth + 45*time.Minute - time.Nanosecond},
			{"at_1400", trialWidth + 45*time.Minute},
		} {
			t.Run(fmt.Sprintf("%d_%s", cost, tc.name), func(t *testing.T) {
				p := trialPlacebo(slot)
				p.At = slot.Add(tc.offset)
				plan := trialChoose(t, h, p)
				trialWantSlot(t, plan, slot.Add(trialWeek), trialWidth)
				got := trialObserve(t, plan, h, assumedMechanism{})
				t.Logf("action=%s references=%v pair=%+v", p.At, plan.Previous, got)
				if got.Excluded || falsePositive(got.Null.Outcome) {
					t.Fatalf("pre-existing cost %d was attributed to the action: %+v", cost, got)
				}
				if got.Null.Outcome == verify.OutcomeNeutral {
					trialMeasured(t, got.Null, plan.End.Sub(p.At))
				} else if !inconclusive(got.Null.Outcome) || got.Null.Reason == "" {
					t.Fatalf("expected neutral or an explained miss: %+v", got)
				}
			})
		}
	}
}

// Once the hour is complete all four real references are available. Move
// the cost change into the next week only and require the corresponding
// verdict. The 30% injection takes 116 to 81.2, short of the gain bar.
func TestWeeklyBoundaryNewChange(t *testing.T) {
	slot := trialSlot().Add(15 * time.Minute)
	p := trialPlacebo(slot)
	p.At = slot.Add(trialWidth + 45*time.Minute)
	for _, tc := range []struct {
		name           string
		cost           int64
		want, injected string
	}{
		{"stable", 100, verify.OutcomeNeutral, verify.OutcomeImproved},
		{"gain", 80, verify.OutcomeImproved, verify.OutcomeImproved},
		{"below_gain", 81, verify.OutcomeNeutral, verify.OutcomeImproved},
		{"regression", 116, verify.OutcomeRegressed, verify.OutcomeNeutral},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := boundaryHistory(t, slot, 100, tc.cost)
			plan := trialChoose(t, h, p)
			trialWantSlot(t, plan, slot.Add(trialWeek), trialWidth)
			if len(plan.Previous) != 4 || !slices.Contains(plan.Previous, slot) {
				t.Fatalf("latest completed reference missing: %v", plan.Previous)
			}
			got := trialObserve(t, plan, h, assumedMechanism{})
			if got.Excluded || got.Null.Outcome != tc.want || got.Injected.Outcome != tc.injected {
				t.Fatalf("want %s/%s, got %+v", tc.want, tc.injected, got)
			}
			for _, d := range []trialDecision{got.Null, got.Injected} {
				trialMeasured(t, d, plan.End.Sub(p.At))
				if d.Weeks != 4 || d.RefBuckets != 96 || d.PostBuckets != 24 ||
					d.RefCalls != 3840 || d.PostCalls != 960 {
					t.Fatalf("incomplete slot evidence: %+v", d)
				}
			}
		})
	}
}

// Actions are instantaneous, but the first reference counter describes
// an entire cycle ending at R. An action even just inside that cycle can
// affect the baseline. The comparison interval includes its left endpoint.
func TestWeeklyBoundaryReferenceExecution(t *testing.T) {
	slot := trialSlot()
	p := trialPlacebo(slot)
	first := slot.Add(-3 * trialWeek)
	for _, tc := range []struct {
		name   string
		offset time.Duration
		veto   bool
	}{
		{"outside_by_one_ns", -FixtureCycle - time.Nanosecond, false},
		{"at_interval_start", -FixtureCycle, true},
		{"inside_by_one_ns", -FixtureCycle + time.Nanosecond, true},
		{"two_minutes_before_label", -2 * time.Minute, true},
		{"just_before_label", -time.Nanosecond, true},
		{"at_label", 0, true},
		{"after_label", time.Nanosecond, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := trialSeries(p, slot, trialWidth)
			h.Acts = []Action{{At: first.Add(tc.offset), Tables: []string{p.Table}}}
			plan := trialChoose(t, h, p)
			trialWantSlot(t, plan, slot, trialWidth)
			if len(plan.Previous) != 3 || !slices.Contains(plan.Previous, first) {
				t.Fatalf("expected first reference %s, got %v", first, plan.Previous)
			}
			got := trialObserve(t, plan, h, assumedMechanism{})
			t.Logf("first_end=%s execution=%s pair=%+v", first, h.Acts[0].At, got)
			if tc.veto {
				trialAbstention(t, got)
				return
			}
			trialWin(t, got, trialLead+trialWidth, 24)
		})
	}
}
