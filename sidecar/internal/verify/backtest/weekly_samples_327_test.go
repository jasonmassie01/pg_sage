package backtest

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"
)

// A separate stream for each draw. Calendar and idle cycles are reused only between
// completed observations. Every price and call count of all four matched jobs is replaced.
type family327 struct {
	name string
	n    int
}

type tape327 struct {
	family327
	p           Placebo
	h           *Memory
	prior, next []Interval
}

func (f family327) tape(t *testing.T) tape327 {
	t.Helper()
	p := trialPlacebo(trialSlot())
	p.Targets = []int64{-317}
	width := time.Duration(f.n) * FixtureCycle
	h := trialSeries(p, trialSlot(), width)
	x := tape327{family327: f, p: p, h: h}
	x.prior, x.next = x.job(t, 1, -317), x.job(t, 0, -317)
	return x
}

func (x tape327) job(t *testing.T, week int, id int64) []Interval {
	t.Helper()
	from := trialSlot().Add(-time.Duration(week) * trialWeek)
	run := in(x.h.Intervals(id), from, from.Add(time.Duration(x.n)*FixtureCycle))
	if len(run) != x.n {
		t.Fatalf("query %d week %d has %d readings, want %d", id, week, len(run), x.n)
	}
	return run
}

// Deviations are proportional to a statement's price. No edge is selected using
// the generated noise, the forecast, or the result of any comparison.
func (f family327) noise(r *rand.Rand, week, i, index, spike int, prev float64) (float64, float64) {
	uniform := func() float64 { return 2*r.Float64() - 1 }
	if index > 0 && f.name != "multi" {
		return 0, 0
	}
	switch f.name {
	case "level":
		return 0, 0
	case "bell":
		return max(-.025, min(.025, .01*r.NormFloat64())), 0
	case "persistent":
		return .65*prev + .007*uniform(), .012 * uniform()
	case "settled":
		if week >= 2 {
			if i == spike {
				return .08 * float64(2*r.IntN(2)-1), 0
			}
			return .006 * uniform(), 0
		}
		return .024 * uniform(), 0
	case "common":
		return .018 * uniform(), 0
	case "multi":
		return .015 * uniform(), .015 * uniform()
	default:
		panic("unknown weekly trial family")
	}
}

func (x tape327) fill(t *testing.T, seed uint64) int64 {
	t.Helper()
	r := rand.New(rand.NewPCG(seed, seed))
	drop := int64(28 + r.IntN(8))
	base := []int64{int64(1500 + r.IntN(2501)), 400, 1700, 5300}
	for week := 3; week >= 0; week-- {
		for j, id := range idsOf(x.p) {
			avg := float64(base[j])
			if week == 0 && x.name == "common" {
				// The third control gets more expensive as the other two and the
				// target get cheaper. Their majority should explain the coincidence.
				avg *= []float64{.75, .75, .75, 1.20}[j]
			}
			if x.h.Stmts[j].QueryID != id {
				t.Fatalf("statement order changed at index %d", j)
			}
			run := x.job(t, week, id)
			var last float64
			spike := r.IntN(len(run))
			for i := range run {
				b, m := x.noise(r, week, i, j, spike, last)
				last = b
				c := int64(5 * (8 + r.IntN(33)))
				x.h.Stmts[j].Calls += c - run[i].Calls
				run[i].Calls, run[i].Rows = c, c
				run[i].Blocks = int64(math.Round(avg*(1+b))) * c
				run[i].Ms = float64(c*(8+int64(j))) * (1 + m)
			}
		}
	}
	return drop
}

func cheap327(iv Interval, pct int64) Interval {
	unit := iv.Blocks / iv.Calls
	iv.Blocks = ((100-pct)*unit + 50) / 100 * iv.Calls
	return iv
}

// Move an exact fifth of the calls across the change. No fresh residuals,
// interpolation of timestamps or rounding of the mixed bucket is involved.
func mix327(t *testing.T, run []Interval, i int, other Interval, seed uint64) {
	t.Helper()
	iv := &run[i]
	if iv.Calls%5 != 0 || iv.Calls != other.Calls || !iv.To.Equal(other.To) {
		t.Fatalf("seed %d cannot mix %+v and %+v", seed, *iv, other)
	}
	iv.Blocks = 4*(iv.Blocks/5) + other.Blocks/5
	// Independently prove that this instance is observable in per-call units.
	// Either comparator failing is a generator failure, never a dropped draw.
	for k, inside := range run {
		if k == i {
			continue
		}
		a, b := iv.Blocks*inside.Calls, inside.Blocks*iv.Calls
		if i == 0 && a <= b || i > 0 && a >= b {
			t.Fatalf("seed %d mixed reading %d overlaps %d: %+v vs %+v", seed, i, k, *iv, inside)
		}
	}
}

// Check the generated labels in integer counters before calling the observer.
// An ordinary aggregate of calls and blocks needs no estimator or forecast.
func price327(run []Interval) float64 {
	var blocks, calls int64
	for _, iv := range run {
		blocks += iv.Blocks
		calls += iv.Calls
	}
	return float64(blocks) / float64(calls)
}

func (x tape327) truth(t *testing.T, seed uint64, aligned bool) {
	t.Helper()
	for week := 1; week <= 3; week++ {
		raw := price327(x.next) / price327(x.job(t, week, x.p.Targets[0]))
		var ratios [3]float64
		for j, id := range x.p.Controls {
			ratios[j] = price327(x.job(t, 0, id)) / price327(x.job(t, week, id))
		}
		a, b, c := ratios[0], ratios[1], ratios[2]
		adjusted := raw / (a + b + c - min(a, b, c) - max(a, b, c))
		ok := adjusted > .80 && adjusted <= 1.15 && max(raw, adjusted)*.70 <= .80
		if aligned {
			ok = max(raw, adjusted) <= .80
		}
		if !ok {
			t.Fatalf("seed=%d week=%d aligned=%t raw=%f adjusted=%f", seed, week, aligned,
				raw, adjusted)
		}
	}
}
