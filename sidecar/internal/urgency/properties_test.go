package urgency_test

import (
	"math"
	"testing"
	"time"

	u "github.com/pg-sage/sidecar/internal/urgency"
)

func rank(f u.Fact) int {
	urgency, _, _, _ := u.Of(u.Signal{At: at, Fact: f})
	return urgency.Rank()
}

func TestRankOrder(t *testing.T) {
	if !(u.None.Rank() < u.Tidy.Rank() && u.Tidy.Rank() < u.Plan.Rank() &&
		u.Plan.Rank() < u.Now.Rank()) {
		t.Error("none < tidy < plan < now does not hold")
	}
}

func TestLessDiskIsNeverLessUrgent(t *testing.T) {
	for _, rate := range []float64{nan, -1, 0, 0.001, 1, 10, 1e6} {
		last := -1
		for free := 5000.0; free >= 0; free -= 0.5 {
			r := rank(disk(free, rate))
			if low := free < 1; low && r < u.Plan.Rank() {
				t.Fatalf("%.1f GB free at %.0f GB a day is not planned", free, rate)
			}
			if r < last {
				t.Fatalf("%.1f GB free at %.0f GB a day is less urgent than more space", free, rate)
			}
			last = r
		}
		if last != u.Now.Rank() {
			t.Errorf("a full disk is not Act now at %.3f GB a day", rate)
		}
	}
}

func TestFasterGrowthIsNeverLessUrgent(t *testing.T) {
	last := -1
	for rate := 0.0; rate < 100; rate += 0.05 {
		if r := rank(disk(100, rate)); r < last {
			t.Fatalf("%.2f GB a day is less urgent than slower growth", rate)
		} else {
			last = r
		}
	}
}

func TestHugeAndTinyRates(t *testing.T) {
	facts := []u.Fact{
		u.Disk{Free: math.MaxInt64, PerDay1h: 1e-300}, u.Disk{Free: 1, PerDay1h: math.Inf(1)},
		counter(1, 1e-300, "bigint"), counter(1, math.Inf(1), "bigint"),
	}
	for i, f := range facts {
		_, by, _, why := u.Of(u.Signal{At: at, Fact: f})
		if by != nil && (by.Before(at) || by.After(at.Add(366*day))) {
			t.Errorf("fact %d: deadline %s (%s)", i, by, why)
		}
	}
}

// A trend of less than a day may raise the urgency and never lower it.
func TestShortTrendOnlyRaises(t *testing.T) {
	const int4 = math.MaxInt32
	raised, held := 0, 0
	for percent := 1; percent < 100; percent++ {
		for _, rate := range []float64{0, 1, 1e3, 1e5, 1e6, 1e7, 1e9} {
			c := counter(int4*int64(percent)/100+1, rate, "integer")
			long := rank(c)
			c.Trend = day - 1
			short := rank(c)
			c.PerDay = u.NotMeasured()
			unknown := rank(c)
			if short != max(long, unknown) {
				t.Errorf("%d%% used, %.0f a day: %d after an hour, %d after a day, %d unmeasured",
					percent, rate, short, long, unknown)
			}
			if short > unknown {
				raised++
			}
			if short > long {
				held++
			}
			if percent >= 95 && min(short, long, unknown) < u.Plan.Rank() {
				t.Errorf("%d%% used at %.0f a day is not planned", percent, rate)
			}
		}
	}
	if raised == 0 || held == 0 {
		t.Errorf("a short trend raised %d and held %d results", raised, held)
	}
}

// A wider key does not help while a column that references it is narrow.
func TestNarrowestColumnDecides(t *testing.T) {
	types := map[string]int64{"smallint": math.MaxInt16, "integer": math.MaxInt32,
		"bigint": math.MaxInt64}
	for key, keyMax := range types {
		for ref, refMax := range types {
			limit, column, ok := counter(1, 0, key, ref).Limit()
			want := key
			if refMax < keyMax {
				want = ref
			}
			if !ok || limit != min(keyMax, refMax) || column != want {
				t.Errorf("key %s, reference %s: limit %d by %q, want %d by %q", key, ref,
					limit, column, min(keyMax, refMax), want)
			}
		}
	}
}

// No ratio, however extreme, interrupts anyone or even makes an issue.
func TestARatioIsNeverAnIssue(t *testing.T) {
	for _, p := range []float64{0, 79, 100, 1e9, math.Inf(1), math.NaN()} {
		if rank(u.Ratio{Name: "any", Percent: p}) != 0 {
			t.Errorf("a ratio of %v became an issue", p)
		}
	}
}

func TestAbandonedSlotIsNeverBelowAWorkingOne(t *testing.T) {
	for free := 0.0; free < 200; free++ {
		for _, rate := range []float64{0, 1, 50} {
			idle := rank(u.Slot{Retained: gb, Disk: disk(free, rate)})
			if busy := rank(u.Slot{Reading: true, Retained: 500 * gb, Disk: disk(free, rate)}); busy > idle {
				t.Fatalf("%.0f GB free: working slot %d, abandoned slot %d", free, busy, idle)
			}
		}
	}
}

func TestUnreachableIsNowAtOnce(t *testing.T) {
	for _, since := range []time.Time{{}, at, at.Add(-30 * day)} {
		if rank(u.Unreachable{Since: since}) != u.Now.Rank() {
			t.Errorf("unreachable since %s is not Act now", since)
		}
	}
}
