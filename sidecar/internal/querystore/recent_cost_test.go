package querystore

import (
	"math"
	"sync"
	"testing"
)

func TestRecentCostBoundary(t *testing.T) {
	// Prior 20 calls at 50 ms. Four calls at 300 ms add exactly 1 s of work.
	total := WindowStat{Calls: 24, TotalMs: 2200}
	latest := recentInterval{calls: 4, ms: 1200, span: 60, age: 90, active: 4}
	check := func(t *testing.T, sample recentInterval) {
		t.Helper()
		got := total.slowdown(sample)
		if got == nil || got.Calls != 4 || got.PriorCalls != 20 || got.MeanMs != 300 || got.BaselineMs != 50 {
			t.Fatalf("latest and prior means = %+v", got)
		}
	}
	check(t, latest)
	latest.span, latest.age = 20, 0
	check(t, latest)
	latest.span, latest.age = 120, 150
	check(t, latest)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			got := total.slowdown(latest)
			if got == nil || got.PriorCalls != 20 || got.MeanMs != 300 || got.BaselineMs != 50 {
				t.Errorf("concurrent comparison = %+v", got)
			}
		})
	}
	wg.Wait()
}

func TestRecentCostQuiet(t *testing.T) {
	for name, edit := range map[string]func(*WindowStat, *recentInterval){
		"empty":               func(w *WindowStat, x *recentInterval) { *w = WindowStat{}; *x = recentInterval{} },
		"reset":               func(w *WindowStat, x *recentInterval) { w.EpochBreaks = 1 },
		"rows decreased":      func(w *WindowStat, x *recentInterval) { x.reset = true },
		"too brief":           func(w *WindowStat, x *recentInterval) { x.span = 19.99 },
		"gap":                 func(w *WindowStat, x *recentInterval) { x.span = 120.01 },
		"future":              func(w *WindowStat, x *recentInterval) { x.age = -1 },
		"old":                 func(w *WindowStat, x *recentInterval) { x.age = 150.01 },
		"sparse":              func(w *WindowStat, x *recentInterval) { x.active = 3 },
		"one call":            func(w *WindowStat, x *recentInterval) { x.calls = 1 },
		"idle":                func(w *WindowStat, x *recentInterval) { x.calls = 0 },
		"too few prior calls": func(w *WindowStat, x *recentInterval) { w.Calls = 23 },
		"negative baseline":   func(w *WindowStat, x *recentInterval) { w.TotalMs = 900 },
		"zero baseline":       func(w *WindowStat, x *recentInterval) { w.TotalMs = x.ms },
		"nan":                 func(w *WindowStat, x *recentInterval) { w.TotalMs = math.NaN() },
		"infinite":            func(w *WindowStat, x *recentInterval) { x.ms = math.Inf(1) },
		"low impact":          func(w *WindowStat, x *recentInterval) { x.ms = 1199 },
		"steady":              func(w *WindowStat, x *recentInterval) { w.TotalMs = 7200 },
		"faster":              func(w *WindowStat, x *recentInterval) { w.TotalMs = 9000 },
		"below ratio":         func(w *WindowStat, x *recentInterval) { w.TotalMs = 23000; x.ms = 8000 },
		"low absolute cost": func(w *WindowStat, x *recentInterval) {
			w.Calls = 100
			w.TotalMs = 5000
			x.calls = 80
			x.ms = 4800
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := WindowStat{Calls: 24, TotalMs: 2200}
			x := recentInterval{calls: 4, ms: 1200, span: 60, age: 90, active: 4}
			edit(&w, &x)
			if got := w.slowdown(x); got != nil {
				t.Fatalf("unexpected warning %+v", got)
			}
		})
	}
}
