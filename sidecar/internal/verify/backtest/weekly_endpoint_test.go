package backtest

import (
	"fmt"
	"testing"
	"time"
)

// With only one sample from the new level last week or one from the old
// level this week, whole-job averages can still look favorable. The
// observer must keep this draw but withhold credit before comparing arms.
func TestWeeklyEndpointAmbiguity(t *testing.T) {
	for _, tc := range []struct {
		name  string
		width int
		level int64
	}{
		{"earlier", 24, 76}, {"later", 24, 76}, {"clean", 24, 76},
		{"earlier", 24, 121}, {"later", 24, 121},
		{"earlier_time", 24, 121}, {"later_time", 24, 121},
		{"mid_cycle", 3, 20}, {"mid_cycle", 5, 20},
		{"clean", 3, 20}, {"clean", 5, 20}, {"jitter", 24, 60},
	} {
		t.Run(fmt.Sprintf("%s_%d_%d", tc.name, tc.width, tc.level), func(t *testing.T) {
			t.Parallel()
			width := time.Duration(tc.width) * FixtureCycle
			p := nullDraw()
			h := trialSeries(p, trialSlot(), width)
			before := endpointRun(t, h, p.Targets[0], 1, tc.width)
			after := endpointRun(t, h, p.Targets[0], 0, tc.width)
			endpointCosts(before, after, tc.name, tc.level)
			t.Logf("previous last=%+v post first=%+v last=%+v", before[len(before)-1],
				after[0], after[len(after)-1])
			plan := trialChoose(t, h, p)
			trialWantSlot(t, plan, trialSlot(), width)
			if tc.name == "clean" || tc.name == "jitter" {
				checkWeeklyGain(t, trialObserve(t, plan, h, assumedMechanism{}), tc.width)
				return
			}
			unusableWeeklyEvidence(t, p, h, plan)
		})
	}
}

func endpointRun(t *testing.T, h *Memory, id int64, week, n int) []Interval {
	t.Helper()
	start := nullWeek(week)
	run := in(h.Intervals(id), start, start.Add(time.Duration(n)*FixtureCycle))
	if len(run) != n {
		t.Fatalf("week %d has %d measurements, want %d", week, len(run), n)
	}
	for i, iv := range run {
		if iv.Calls != 10 || iv.Blocks != 1000 || iv.Ms != 100 {
			t.Fatalf("unexpected baseline in week %d reading %d: %+v", week, i, iv)
		}
	}
	return run
}

func endpointCosts(before, after []Interval, kind string, level int64) {
	set := func(iv *Interval, v int64) {
		if kind == "earlier_time" || kind == "later_time" {
			iv.Ms = float64(v)
			return
		}
		iv.Blocks = v * iv.Calls
	}
	for i := range after {
		set(&after[i], level)
	}
	switch kind {
	case "earlier", "earlier_time":
		set(&before[len(before)-1], level)
	case "later", "later_time":
		set(&after[0], 100)
	case "mid_cycle":
		// One collector interval includes five calls at each level.
		mid := len(before) / 2
		set(&before[mid], (100+level)/2)
		for i := mid + 1; i < len(before); i++ {
			set(&before[i], level)
		}
	case "jitter":
		for i := range after {
			d := int64(1 - 2*(i%2))
			set(&before[i], 100+4*d)
			set(&after[i], level-3*d)
		}
	}
}
