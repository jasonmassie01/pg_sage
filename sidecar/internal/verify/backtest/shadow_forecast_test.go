package backtest

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/verify"
)

// The fixture's statement totals include the future, even at a historical timestamp.
// Only the preselected query IDs and the observed prefix may inform the plan.
type trialFence struct {
	History
	until  time.Time
	leaked bool
}

func (f *trialFence) limit(end time.Time) error {
	if end.After(f.until) {
		f.leaked = true
		return errors.New("forecast reached beyond the action")
	}
	return nil
}

func (f *trialFence) Span(ctx context.Context) (time.Time, time.Time, bool, error) {
	first, last, ok, err := f.History.Span(ctx)
	if last.After(f.until) {
		last = f.until
	}
	return first, last, ok, err
}

func (f *trialFence) Statements(context.Context, time.Time) ([]Statement, error) {
	f.leaked = true
	return nil, errors.New("forecast requested full fixture totals")
}

func (f *trialFence) Actions(ctx context.Context, a, b time.Time) ([]Action, error) {
	if err := f.limit(b); err != nil {
		return nil, err
	}
	return f.History.Actions(ctx, a, b)
}

func (f *trialFence) Window(ctx context.Context, ids []int64, a, b time.Time,
	w time.Duration) (verify.CounterWindow, error) {
	if err := f.limit(b); err != nil {
		return verify.CounterWindow{}, err
	}
	return f.History.Window(ctx, ids, a, b, w)
}

func (f *trialFence) Seasonal(ctx context.Context, ids []int64, a, b time.Time,
	weeks int) (verify.Series, error) {
	if err := f.limit(b); err != nil {
		return nil, err
	}
	return f.History.Seasonal(ctx, ids, a, b, weeks)
}

const (
	trialWeek  = 7 * day
	trialWidth = 2 * time.Hour
	trialLead  = 5 * day
)

func trialSlot() time.Time {
	return time.Date(2026, 11, 18, 11, 0, 0, 0, time.UTC)
}

func trialPlacebo(slot time.Time) Placebo {
	return Placebo{
		At: slot.Add(-trialLead), Table: "reports.rollup", Kind: verify.AttributionIndex,
		Targets: []int64{-9103, 71411}, Controls: []int64{8287, -55031, 90409},
	}
}

// Three real prior bursts, a separately observable slot, and a subsequent slot.
// Zero deltas are actual observations. Removing a cycle is a different intervention.
func trialSeries(p Placebo, slot time.Time, width time.Duration) *Memory {
	first := slot.Add(-4*trialWeek + 6*time.Hour)
	last := slot.Add(trialWeek + 4*time.Hour)
	series := map[int64][]Interval{}
	var statements []Statement
	for i, id := range idsOf(p) {
		table, count := "reports.untouched", int64(20)
		if i < len(p.Targets) {
			table, count = p.Table, int64(10+20*i)
		}
		var calls int64
		for at := first.Add(FixtureCycle); !at.After(last); at = at.Add(FixtureCycle) {
			n := count
			if table == p.Table && (at.Sub(slot)+4*trialWeek)%trialWeek >= width {
				n = 0
			}
			iv := Interval{To: at, Calls: n, Rows: n, Blocks: 100 * n, Ms: float64(10 * n)}
			series[id] = append(series[id], iv)
			calls += n
		}
		statements = append(statements, Statement{QueryID: id, Tables: []string{table},
			Calls: calls})
	}
	return NewMemory("custom cadence", first, statements, nil, series, nil)
}

func trialEdit(h *Memory, ids []int64, from, to time.Time, edit func(*Interval)) {
	for _, id := range ids {
		slot := in(h.ivs[id], from, to)
		for i := range slot {
			edit(&slot[i])
		}
	}
}

func trialIdle(iv *Interval) {
	*iv = Interval{To: iv.To}
}

func trialActive(iv *Interval) {
	*iv = Interval{To: iv.To, Calls: 20, Rows: 20, Blocks: 2000, Ms: 200}
}

func trialWantSlot(t *testing.T, got trialPlan, start time.Time, width time.Duration) {
	t.Helper()
	if !got.Start.Equal(start) || !got.End.Equal(start.Add(width)) {
		t.Fatalf("forecast %s..%s, want %s..%s", got.Start, got.End, start, start.Add(width))
	}
}

func TestShadowForecast(t *testing.T) {
	for _, tc := range []struct {
		name         string
		slot         time.Time
		offset, wait time.Duration
	}{
		{"ordinary_weekday", trialSlot(), -trialLead, 0},
		{"right_before", trialSlot(), -time.Minute, 0},
		{"at_first_cycle", trialSlot(), 0, 0},
		{"partial_current", trialSlot(), 30 * time.Minute, trialWeek},
		{"completed_current", trialSlot(), trialWidth, trialWeek},
		{"cross_midnight", trialSlot().Add(36 * time.Hour), -4 * day, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := trialPlacebo(tc.slot)
			p.At = tc.slot.Add(tc.offset)
			h := trialSeries(p, tc.slot, trialWidth)
			plan := trialChoose(t, h, p)
			trialWantSlot(t, plan, tc.slot.Add(tc.wait), trialWidth)
			if !maps.Equal(plan.Weights, map[int64]float64{p.Targets[0]: .25, p.Targets[1]: .75}) {
				t.Fatalf("weights are not the pre-action 1:3 call mix: %v", plan.Weights)
			}
			for _, ref := range plan.Previous {
				if ref.Add(trialWidth).After(p.At.Truncate(time.Hour)) {
					t.Fatalf("incomplete pre-action reference %s at %s", ref, p.At)
				}
			}
		})
	}
}

func TestShadowForecastIgnoresFuture(t *testing.T) {
	slot := trialSlot()
	p := trialPlacebo(slot)
	p.Table = "other_schema.after_hours"
	p.Targets, p.Controls = []int64{800001, -4201}, []int64{36, 91, -87}
	h := trialSeries(p, slot, trialWidth)
	a := trialChoose(t, h, p)
	trialWantSlot(t, a, slot, trialWidth)
	trialEdit(h, p.Targets, p.At, h.last, trialIdle)
	b := trialChoose(t, h, p)
	trialWantSlot(t, b, slot, trialWidth)
	if !slices.Equal(a.Previous, b.Previous) || !maps.Equal(a.Weights, b.Weights) {
		t.Fatalf("future changed a forecast: %+v vs %+v", a, b)
	}
	pair := trialObserve(t, b, h, assumedMechanism{})
	trialAbstention(t, pair)
}

func TestShadowFallback(t *testing.T) {
	slot := trialSlot()
	p := trialPlacebo(slot)
	for _, name := range []string{"daily", "two_weeks", "split_slot", "drifting", "idle"} {
		t.Run(name, func(t *testing.T) {
			h := trialSeries(p, slot, trialWidth)
			switch name {
			case "daily":
				trialEdit(h, p.Targets, h.first, h.last, trialActive)
			case "two_weeks":
				trialEdit(h, p.Targets, h.first, slot.Add(-2*trialWeek), trialIdle)
			case "split_slot":
				for k := 1; k <= 3; k++ {
					at := slot.Add(-time.Duration(k)*trialWeek + time.Hour)
					trialEdit(h, p.Targets, at, at.Add(30*time.Minute), trialIdle)
				}
			case "drifting":
				at := slot.Add(-trialWeek)
				trialEdit(h, p.Targets, at, at.Add(trialWidth), trialIdle)
				trialEdit(h, p.Targets, at.Add(3*time.Hour), at.Add(5*time.Hour), trialActive)
			case "idle":
				trialEdit(h, p.Targets, h.first, h.last, trialIdle)
			}
			plan := trialChoose(t, h, p)
			if !plan.Start.IsZero() {
				t.Fatalf("unreliable history selected a weekly slot: %+v", plan)
			}
			before, err := replay(context.Background(), h, p, FixtureCycle)
			if err != nil {
				t.Fatal(err)
			}
			pair := trialObserve(t, plan, h, assumedMechanism{})
			if pair.Excluded != before.excluded || pair.Null.Outcome != before.v2 ||
				pair.Injected.Outcome != before.v2Injected {
				t.Fatalf("fallback differs: %+v vs %+v", before, pair)
			}
		})
	}
}

func TestShadowBucketBoundary(t *testing.T) {
	slot := trialSlot()
	p := trialPlacebo(slot)
	short := trialSeries(p, slot, 2*FixtureCycle)
	if plan := trialChoose(t, short, p); !plan.Start.IsZero() {
		t.Fatalf("two real buckets cannot support comparison: %+v", plan)
	}
	width := 3 * FixtureCycle
	h := trialSeries(p, slot, width)
	plan := trialChoose(t, h, p)
	trialWantSlot(t, plan, slot, width)
	pair := trialObserve(t, plan, h, assumedMechanism{})
	trialWin(t, pair, trialLead+width, 3)
}
