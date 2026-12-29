package backtest

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/pg-sage/sidecar/internal/baseline"
	"github.com/pg-sage/sidecar/internal/verify"
)

// Offline calibration only. The existing watch still ends by 72 hours. This
// experiment chooses either that replay or one complete recurring slot before
// seeing any post-action counters. It cannot change a watch, defer undo, or
// revive a reverted change. A weekly slot must finish within a week plus its
// own length. A zero start selects the unmodified historical replay.
const calendarWeek = 7 * day

type weeklyForecast struct {
	step       Placebo
	cycle      time.Duration
	start, end time.Time
	previous   []time.Time
	reference  verify.Series
	weights    map[int64]float64
}

type activeSlot struct {
	start time.Time
	width time.Duration
}

func forecastWeekly(ctx context.Context, h History, p Placebo,
	cycle time.Duration) (weeklyForecast, error) {
	if err := ctx.Err(); err != nil {
		return weeklyForecast{}, err
	}
	if err := validateWeekly(h, p, cycle); err != nil {
		return weeklyForecast{}, err
	}
	p.Targets, p.Controls = slices.Clone(p.Targets), slices.Clone(p.Controls)
	base := weeklyForecast{step: p, cycle: cycle}
	if p.Kind == verify.AttributionGlobal || len(p.Controls) < verify.MinControls {
		return base, nil
	}
	first, _, ok, err := h.Span(ctx)
	if err != nil {
		return weeklyForecast{}, fmt.Errorf("read weekly history start: %w", err)
	}
	// Use completed UTC hours, starting with the first cycle after the snapshot.
	until := p.At.UTC().Truncate(time.Hour)
	from := first.UTC().Truncate(cycle).Add(cycle)
	if limit := until.Add(-baseline.DefaultWeeks * calendarWeek); from.Before(limit) {
		from = limit
	}
	if !ok || !from.Before(until) {
		return base, nil
	}
	w, err := h.Window(ctx, p.Targets, from, until, cycle)
	if err != nil {
		return weeklyForecast{}, fmt.Errorf("read earlier target activity: %w", err)
	}
	if w.EpochBreak || !completeCycles(w.Series, p.Targets, from, until, cycle) {
		return base, nil
	}
	f := base.schedule(targetSlots(w.Series, p.Targets, cycle), w.Series, from, until)
	// Freeze controls on the same completed slots, only for scheduled draws.
	for _, at := range f.previous {
		end := at.Add(f.end.Sub(f.start))
		ref, err := h.Window(ctx, p.Controls, at, end, cycle)
		if err != nil {
			return weeklyForecast{}, fmt.Errorf("read earlier controls: %w", err)
		}
		if ref.EpochBreak || !completeCycles(ref.Series, p.Controls, at, end, cycle) {
			return base, nil
		}
		for _, id := range p.Controls {
			f.reference[id] = append(f.reference[id], ref.Series[id]...)
		}
	}
	return f, nil
}

func validateWeekly(h History, p Placebo, cycle time.Duration) error {
	switch {
	case h == nil:
		return errors.New("weekly comparison needs a history")
	case p.At.IsZero():
		return errors.New("weekly comparison needs an action time")
	case cycle <= 0 || time.Hour%cycle != 0:
		return fmt.Errorf("collector cycle %s must divide an hour", cycle)
	case p.Kind != verify.AttributionIndex && p.Kind != verify.AttributionGlobal:
		return fmt.Errorf("unsupported comparison kind %q", p.Kind)
	case len(p.Targets) == 0:
		return errors.New("weekly comparison needs at least one target")
	}
	seen := map[int64]bool{}
	for _, id := range idsOf(p) {
		if seen[id] {
			return fmt.Errorf("query %d repeated across targets or controls", id)
		}
		seen[id] = true
	}
	return nil
}

// An explicit idle observation is distinct from a missing cycle. Require
// exactly one counter bucket per expected start, including the silent gap.
func completeCycles(s verify.Series, ids []int64, from, to time.Time, cycle time.Duration) bool {
	if !to.After(from) || to.Sub(from)%cycle != 0 {
		return false
	}
	for _, id := range ids {
		if len(s[id]) != int(to.Sub(from)/cycle) {
			return false
		}
		for i, b := range s[id] {
			if !b.Start.Equal(from.Add(time.Duration(i)*cycle)) || b.Calls < 0 || b.Rows < 0 ||
				!(b.Blocks >= 0 && b.TotalMs >= 0) || math.IsInf(b.Blocks, 0) ||
				math.IsInf(b.TotalMs, 0) {
				return false
			}
		}
	}
	return true
}

// A single schedule must describe every target. Multiple jobs in the
// same week, different cadences or targets missing mid-slot are ambiguous.
func targetSlots(s verify.Series, ids []int64, cycle time.Duration) []activeSlot {
	var slots []activeSlot
	open := false
	for i, b := range s[ids[0]] {
		active := b.Calls > 0
		for _, id := range ids[1:] {
			if (s[id][i].Calls > 0) != active {
				return nil
			}
		}
		if active && !open {
			slots = append(slots, activeSlot{start: b.Start.UTC()})
		}
		if active {
			slots[len(slots)-1].width += cycle
		}
		open = active
	}
	return slots
}

func (f weeklyForecast) schedule(slots []activeSlot, s verify.Series,
	from, until time.Time) weeklyForecast {
	// A clipped first run cannot establish its start. A clipped last run
	// may agree with the forecast but cannot provide a complete reference.
	if len(slots) > 0 && slots[0].start.Equal(from) {
		slots = slots[1:]
	}
	if len(slots) < baseline.MinWeeks {
		return f
	}
	width := slots[0].width
	if width < verify.DefaultMinBuckets*f.cycle || width >= calendarWeek {
		return f
	}
	var starts []time.Time
	for i, slot := range slots {
		if slot.start.Sub(slots[0].start) != time.Duration(i)*calendarWeek {
			return f
		}
		if slot.width < width && slot.start.Add(slot.width).Equal(until) {
			break
		}
		if slot.width != width {
			return f
		}
		starts = append(starts, slot.start)
	}
	if len(starts) < baseline.MinWeeks {
		return f
	}
	next := starts[len(starts)-1].Add(calendarWeek)
	if next.Before(f.step.At) {
		// Skip a burst already in progress. A completely missed recurrence
		// instead invalidates the schedule.
		if !next.Add(width).After(until) {
			return f
		}
		next = next.Add(calendarWeek)
	}
	if next.Before(f.step.At) || next.After(f.step.At.Add(calendarWeek)) {
		return f
	}
	f.previous, f.start, f.end = starts, next, next.Add(width)
	f.reference = f.references(s, from, f.step.Targets)
	f.weights = verify.FrozenWeights(f.reference, f.step.Targets)
	return f
}

// The caller already checked coverage, cadence and all window boundaries.
// Preserve the original cycle timestamps, including their distinct weeks.
func (f weeklyForecast) references(s verify.Series, from time.Time, ids []int64) verify.Series {
	out := verify.Series{}
	width := int(f.end.Sub(f.start) / f.cycle)
	for _, at := range f.previous {
		left := int(at.Sub(from) / f.cycle)
		for _, id := range ids {
			out[id] = append(out[id], s[id][left:left+width]...)
		}
	}
	return out
}
