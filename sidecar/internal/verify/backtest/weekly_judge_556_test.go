package backtest

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/verify"
)

// Independent offline judge for 556c17450a9e34b1191fee67c8a33dc6c6891ee0.
// The planner gets a fenced prefix. Use the original replay mask on both arms.
// Each parallel subtest owns its history, counters and random stream.
func TestWeeklyJudge556(t *testing.T) {
	if InjectedDrop != 0.30 || FixtureCycle != 5*time.Minute || placeboCriterion.MinGainPct != 20 ||
		placeboCriterion.RegressPct != 15 || verify.DefaultAlpha != 0.05 {
		t.Fatal("unexpected injection, sampling interval, verdict thresholds or alpha")
	}
	for _, f := range []struct {
		name string
		seed int64
	}{
		{FixtureSeasonalWeek, 1984804532},
		{FixtureTrafficShift, 1956828488},
		{FixtureNoisyNeighbour, 1939013688},
		{FixtureDeployBreaks, 1413945214},
		{FixtureWeeklyOnly, 1222594502},
	} {
		t.Run(f.name, func(t *testing.T) {
			t.Parallel()
			j556Published(t, f.name, f.seed)
		})
	}
	for _, g := range []struct {
		seed uint64
		rows []string
	}{
		{1100963715, []string{"steady", "sustained", "slowdown"}},
		{1594782529, []string{"mix", "common", "jitter"}},
		{1014657639, []string{"past", "earlier", "later"}},
		{1761794574, []string{"partial_before", "partial_after", "edge_sustained"}},
		{1782163427, []string{"bridge", "bridge_sustained"}},
	} {
		for _, row := range g.rows {
			t.Run(row, func(t *testing.T) {
				t.Parallel()
				j556Generated(t, row, g.seed)
			})
		}
	}
}

// Two-sided Wilson score interval. Never infer a rate from an empty cohort.
func j556Rate(k, n int) string {
	if n == 0 {
		return "0/0[NA]"
	}
	const z = 1.959963984540054
	x, m := float64(k), float64(n)
	center := (x + z*z/2) / (m + z*z)
	half := z * math.Sqrt(x*(1-x/m)+z*z/4) / (m + z*z)
	return fmt.Sprintf("%d/%d=%.2f%%[%.2f,%.2f]", k, n, 100*x/m,
		100*max(0, center-half), 100*min(1, center+half))
}

type j556Totals struct {
	draws, excluded, falseCalls, withheld, detected int
	firstFalse, firstMiss                           int
}

func (c *j556Totals) add(i int, excluded bool, null, injected string) {
	c.draws++
	if excluded {
		c.excluded++
		return
	}
	switch null {
	case verify.OutcomeImproved, verify.OutcomeRegressed:
		c.falseCalls++
		if c.firstFalse == 0 {
			c.firstFalse = i
		}
	case verify.OutcomeInsufficient, verify.OutcomeUnverifiable:
		c.withheld++
	}
	if injected == verify.OutcomeImproved {
		c.detected++
	} else if c.firstMiss == 0 {
		c.firstMiss = i
	}
}

func (c j556Totals) report(t *testing.T, label string, gate bool) {
	n := c.draws - c.excluded
	t.Logf("%s pairs=%d excluded=%d null_abstain=%d false=%s detected=%s "+
		"misses=%d first_false=%d first_miss=%d", label, c.draws, c.excluded,
		c.withheld, j556Rate(c.falseCalls, n), j556Rate(c.detected, n),
		n-c.detected, c.firstFalse, c.firstMiss)
	if gate && (c.draws != 300 || n == 0 || c.falseCalls*100 > n*2 || c.detected*100 < n*90) {
		t.Errorf("%s missed the published per-fixture bar or denominator", label)
	}
}

func j556Published(t *testing.T, name string, seed int64) {
	ctx := context.Background()
	h, err := Fixture(name)
	if err != nil {
		t.Fatal(err)
	}
	cfg := fixtureConfig(name, seed)
	w, err := replayWindow(ctx, h, cfg, cfg.Now())
	if err != nil {
		t.Fatal(err)
	}
	draws, err := drawFor(ctx, h, cfg, w)
	if err != nil || len(draws) != 300 {
		t.Fatalf("seed=%d pairs=%d err=%v", seed, len(draws), err)
	}
	t.Logf("fixture=%s seed=%d Wilson95 percent", name, seed)
	var before, after, delayed, sparse j556Totals
	for i, p := range draws {
		plan := trialChoose(t, h, p)
		base, err := replay(ctx, h, p, FixtureCycle)
		if err != nil {
			t.Fatalf("draw %d old replay: %v", i+1, err)
		}
		pair := trialObserve(t, plan, h, assumedMechanism{})
		a, b := pair.Null.Outcome, pair.Injected.Outcome
		if pair.Excluded != base.excluded {
			t.Fatalf("draw %d changed the original exclusion", i+1)
		}
		before.add(i+1, base.excluded, base.v2, base.v2Injected)
		after.add(i+1, base.excluded, a, b)
		if name == FixtureWeeklyOnly && (p.Table == "public.t5" || p.Table == "public.t6") {
			sparse.add(i+1, base.excluded, a, b)
		}
		if !plan.Start.IsZero() {
			delayed.add(i+1, base.excluded, a, b)
		} else if a != base.v2 || b != base.v2Injected {
			t.Fatalf("draw %d changed the ordinary route", i+1)
		}
	}
	before.report(t, "original", false)
	after.report(t, "candidate", true)
	delayed.report(t, "scheduled", false)
	if name == FixtureWeeklyOnly {
		sparse.report(t, "weekly_tables", false)
	}
}

const (
	j556N    = 64
	j556Week = 7 * 24 * time.Hour
)

type j556Case struct {
	row            string
	slot           time.Time
	draw           Placebo
	n, cut, tenths int
	middle, end    int64
}

// Use the same stream for matched rows within a group. Each trial can
// also be regenerated directly from its one-based index.
func j556Sample(row string, seed uint64, i int) (j556Case, *rand.Rand) {
	r := rand.New(rand.NewPCG(seed, uint64(i)))
	slot := time.Date(2025, 3, 1, 0, 0, 0, 0, time.UTC).
		Add(time.Duration(r.IntN(2016)) * FixtureCycle)
	lead := []time.Duration{FixtureCycle, 73 * time.Hour, 6 * day,
		time.Duration(6+r.IntN(6*1440-5)) * time.Minute}[r.IntN(4)]
	p := Placebo{Kind: verify.AttributionIndex, Table: "sample.batches", At: slot.Add(-lead),
		Targets: []int64{17311, -8434}, Controls: []int64{-233, 3182, 46807}}
	if row != "mix" && r.IntN(2) == 0 {
		p.Targets = p.Targets[:1]
	}
	n := 3 + r.IntN(34)
	if row == "bridge" || row == "bridge_sustained" {
		n = 24 + r.IntN(13)
	}
	return j556Case{row: row, slot: slot, draw: p, n: n, cut: 1 + r.IntN(n-1),
		tenths: 1 + r.IntN(9), middle: 875 + int64(r.IntN(13)), end: 775 + int64(r.IntN(6))}, r
}

// Costs per call in thousandths. k=1 is last week's job and k=0 is the
// next one. The mixed end reading is a sum of actual old and new calls.
// For the bridge, the two readings on opposite sides of the action match.
func (c j556Case) price(k, j int, control bool) (int64, int64) {
	if c.row == "common" && k == 0 {
		return 700, 700
	}
	if control || k > 1 {
		return 1000, 1000
	}
	if c.row == "partial_before" || c.row == "partial_after" {
		v := c.mixedPrice(k, j)
		return v, v
	}
	switch c.row {
	case "sustained", "edge_sustained":
		if k == 0 {
			return 700, 700
		}
	case "slowdown":
		if k == 0 {
			return 700, 1500
		}
	case "past":
		return 700, 700
	case "earlier":
		if k == 0 || j >= c.cut {
			return 700, 700
		}
	case "later":
		if k == 0 && j >= c.cut {
			return 700, 700
		}
	case "bridge", "bridge_sustained":
		tail, head := k == 1 && j == c.n-1, k == 0 && j == 0
		if c.row == "bridge" && (tail || head) {
			return c.middle, c.middle
		}
		if k == 0 {
			return c.end, c.end
		}
	}
	return 1000, 1000
}

func (c j556Case) mixedPrice(k, j int) int64 {
	switch {
	case c.row == "partial_before" && k == 1 && j == c.n-1:
		return int64(1000 - 30*c.tenths)
	case c.row == "partial_after" && k == 0 && j == 0:
		return int64(700 + 30*c.tenths)
	case k == 0:
		return 700
	default:
		return 1000
	}
}

func (c j556Case) reading(r *rand.Rand, id int64, k, j int, control bool, at time.Time) Interval {
	calls := int64(10 * (1 + r.IntN(6)))
	if c.row == "mix" && !control {
		calls = 10
		if (id == 17311) == (k == 0) {
			calls = 90
		}
	}
	b, m := c.price(k, j, control)
	if c.row == "jitter" {
		b += int64(r.IntN(101) - 50)
		m += int64(r.IntN(161) - 80)
	}
	if id == -8434 {
		b, m = 4*b, 4*m
	}
	return Interval{To: at, Calls: calls, Rows: calls,
		Blocks: b * calls, Ms: float64(m*calls) / 100}
}

// Build raw, complete collector history independently of the published
// generator and builder's synthetic histories. Zeroes are observed silence.
func (c j556Case) history(r *rand.Rand) *Memory {
	start := c.slot.Add(-27 * day)
	end := c.slot.Add(4 * day)
	span := int(end.Sub(start) / FixtureCycle)
	ivs := make(map[int64][]Interval)
	var stmts []Statement
	for i, id := range idsOf(c.draw) {
		control := i >= len(c.draw.Targets)
		table := c.draw.Table
		if control {
			table = "sample.background"
		}
		a := make([]Interval, span)
		var calls int64
		for j := range a {
			at := start.Add(time.Duration(j+1) * FixtureCycle)
			a[j].To = at
			if control {
				a[j] = Interval{To: at, Calls: 30, Rows: 30, Blocks: 30000, Ms: 300}
			}
		}
		for k := 3; k >= 0; k-- {
			slot := c.slot.Add(-time.Duration(k) * j556Week)
			left := int(slot.Sub(start)/FixtureCycle) - 1
			for j := range c.n {
				at := slot.Add(time.Duration(j) * FixtureCycle)
				a[left+j] = c.reading(r, id, k, j, control, at)
			}
		}
		for _, iv := range a {
			calls += iv.Calls
		}
		ivs[id] = a
		stmts = append(stmts, Statement{QueryID: id, Tables: []string{table}, Calls: calls})
	}
	return NewMemory(c.row, start, stmts, nil, ivs, nil)
}

func (c j556Case) support(h *Memory) (prior, post int64) {
	for _, id := range c.draw.Targets {
		for _, v := range h.Intervals(id) {
			if v.To.Before(c.draw.At) {
				prior += v.Calls
			} else {
				post += v.Calls
			}
		}
	}
	return prior, post
}

func (c j556Case) run(t *testing.T, r *rand.Rand) trialPair {
	h := c.history(r)
	prior, post := c.support(h)
	plan := trialChoose(t, h, c.draw)
	if !plan.Start.Equal(c.slot) || !plan.End.Equal(c.slot.Add(time.Duration(c.n)*FixtureCycle)) ||
		len(plan.Previous) != 3 {
		t.Fatalf("wrong planned slot or history: %+v", plan)
	}
	pair := trialObserve(t, plan, h, assumedMechanism{})
	if pair.Excluded {
		t.Fatal("excluded a complete generated case")
	}
	for _, d := range []trialDecision{pair.Null, pair.Injected} {
		if inconclusive(d.Outcome) {
			if d.Reason == "" {
				t.Fatal("unexplained abstention")
			}
			continue
		}
		trialMeasured(t, d, plan.End.Sub(c.draw.At))
		if d.PostBuckets != c.n || d.RefBuckets != 3*c.n || d.Weeks != 3 ||
			d.RefCalls != prior || d.PostCalls != post {
			t.Fatalf("wrong sample support: %+v", d)
		}
	}
	return pair
}

// For a real embedded step use the unmodified arm. A second injection
// compounds that effect. Timing rows also have no clean injected reference.
func j556Truth(row string) (want string, paired bool) {
	switch row {
	case "sustained", "edge_sustained", "bridge_sustained":
		return verify.OutcomeImproved, false
	case "slowdown":
		return verify.OutcomeRegressed, false
	case "steady", "mix", "common", "jitter":
		return "", true
	default:
		return "", false
	}
}

func (c j556Case) witness(i int, pair trialPair) string {
	prev, _ := c.price(1, c.n-1, false)
	first, _ := c.price(0, 0, false)
	last, _ := c.price(0, c.n-1, false)
	return fmt.Sprintf("i=%d n=%d lead=%s targets=%d cut=%d tenths=%d "+
		"nominal_blocks=%d/%d/%d raw=%s second=%s", i, c.n, c.slot.Sub(c.draw.At),
		len(c.draw.Targets), c.cut, c.tenths, prev, first, last,
		pair.Null.Outcome, pair.Injected.Outcome)
}

func j556Generated(t *testing.T, row string, seed uint64) {
	want, paired := j556Truth(row)
	var good, up, down, withheld, second int
	var first string
	for i := 1; i <= j556N; i++ {
		c, r := j556Sample(row, seed, i)
		pair := c.run(t, r)
		raw := pair.Null.Outcome
		switch raw {
		case verify.OutcomeImproved:
			up++
		case verify.OutcomeRegressed:
			down++
		case verify.OutcomeInsufficient, verify.OutcomeUnverifiable:
			withheld++
		}
		hit := pair.Injected.Outcome == verify.OutcomeImproved
		if hit {
			second++
		}
		ok := raw == want
		if want == "" {
			ok = raw != verify.OutcomeImproved && raw != verify.OutcomeRegressed
		}
		if ok {
			good++
		}
		if first == "" && (!ok || paired && !hit) {
			first = c.witness(i, pair)
		}
	}
	t.Logf("row=%s seed=%d n=%d raw_improved=%d raw_regressed=%d abstain=%d neutral=%d "+
		"correct=%s errors=%s second_improved=%s paired=%t first_failure={%s}", row, seed, j556N,
		up, down, withheld, j556N-up-down-withheld, j556Rate(good, j556N),
		j556Rate(j556N-good, j556N), j556Rate(second, j556N), paired, first)
	if want == "" && !paired && good != j556N {
		t.Errorf("%s falsely attributed a change outside the action", row)
	}
	if paired && (100*(j556N-good) > 2*j556N || 100*second < 90*j556N) {
		t.Errorf("%s missed the false positive or detection bar", row)
	}
	if want != "" && 100*good < 90*j556N {
		t.Errorf("%s missed a sustained %s control", row, want)
	}
}
