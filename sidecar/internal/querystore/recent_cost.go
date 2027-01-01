package querystore

import "math"

// RecentSlowdown contrasts one fresh collection interval with the other calls
// in this statement's window. A timing difference by itself cannot name a cause.
type RecentSlowdown struct {
	Calls      int64   `json:"calls"`
	PriorCalls int64   `json:"prior_calls"`
	MeanMs     float64 `json:"mean_ms"`
	BaselineMs float64 `json:"baseline_ms"`
}

// recentInterval is the last pair in capture order, including an idle or
// broken pair. Never scan back to an older, more dramatic interval.
type recentInterval struct {
	calls     int64
	ms        float64
	age, span float64
	active    int
	reset     bool
}

func (w WindowStat) slowdown(x recentInterval) *RecentSlowdown {
	// The first-hour page normally has minute samples. A long gap, a keyframe,
	// or a counter reset makes this a poor comparison, even if load ranks high.
	if w.EpochBreaks != 0 || x.reset || x.active < 4 || x.calls < 4 ||
		x.calls > w.Calls || w.Calls-x.calls < 20 ||
		!(x.span >= 20 && x.span <= 120 && x.age >= 0 && x.age <= 150) {
		return nil
	}
	prior := w.Calls - x.calls
	baseline := (w.TotalMs - x.ms) / float64(prior)
	current := x.ms / float64(x.calls)
	if !(baseline > 0 && current >= 3*baseline && current-baseline >= 100) ||
		math.IsInf(current, 0) || (current-baseline)*float64(x.calls) < 1000 {
		return nil
	}
	return &RecentSlowdown{Calls: x.calls, PriorCalls: prior, MeanMs: current, BaselineMs: baseline}
}
