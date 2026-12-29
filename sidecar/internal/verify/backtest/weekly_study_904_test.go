package backtest

import (
	"encoding/binary"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/verify"
)

// Cost levels are integer thousandths of each statement's own price. The action
// falls in silence. The two timing twins differ at exactly one active end label.
// A week index of zero means the next run, one means the last prior run.
type j904Design struct {
	mode                string
	prior               bool
	p                   Placebo
	slot                time.Time
	n, metric           int
	noise, phase, level int64
	prices              []int64
}

const (
	j904Gain = iota
	j904Loss
	j904Time
)

func j904Draw(mode string, seed uint64, prior bool, i int) j904Design {
	var key [32]byte
	binary.LittleEndian.PutUint64(key[:8], seed)
	binary.LittleEndian.PutUint64(key[8:16], uint64(i))
	if prior {
		key[16] = 1
	}
	r := rand.New(rand.NewChaCha8(key))
	slot := time.Date(2026, 4, 1+r.IntN(28), r.IntN(24), 5*r.IntN(12), 0, 0, time.UTC)
	p := Placebo{Kind: verify.AttributionIndex, Table: "sample.aggregate",
		At:      slot.Add(-time.Duration(50*60+r.IntN(80*60)) * time.Minute),
		Targets: []int64{811, -926}, Controls: []int64{125, 301, -418, 708, 915}}
	if mode != "mix" && r.IntN(2) == 0 {
		p.Targets = p.Targets[:1]
	}
	p.Controls = p.Controls[:3+r.IntN(3)]
	s := j904Design{mode: mode, prior: prior, p: p, slot: slot, n: 16 + r.IntN(17),
		noise: int64(34 + r.IntN(12)), phase: int64(1 - 2*r.IntN(2)), metric: r.IntN(3)}
	s.level = int64(1280 + 4*r.IntN(16))
	if s.metric == j904Gain {
		s.level = 2000 - s.level
	}
	for range idsOf(p) {
		s.prices = append(s.prices, int64(1+r.IntN(11)))
	}
	switch mode {
	case "common":
		s.level = int64(780 + r.IntN(151))
	case "mix":
		s.prices[1] = 8 * s.prices[0]
	case "alias":
		s.metric, s.level = j904Gain, 700
	}
	return s
}

func (s j904Design) edge() (week, k int) {
	if s.prior {
		return 1, s.n - 1
	}
	return 0, 0
}

func (s j904Design) cost(week, k int, aligned bool) int64 {
	normal, other := int64(1000), s.level
	if week == 0 {
		normal, other = other, normal
	}
	w, edge := s.edge()
	if week == w && k == edge && !aligned {
		if s.mode == "whole" {
			return other
		}
		return (3*normal + other) / 4
	}
	if k == 0 || k == s.n-1 {
		return normal
	}
	if (s.mode == "older" && week >= 2) || s.mode == "ongoing" {
		return normal + s.noise*s.phase*int64(1-2*((k+week)%2))
	}
	return normal
}

// Construct the first post bucket from distinct per-call amounts. One quarter
// at 1000 and three quarters at 600 have the same mean as all calls at 700.
func j904Alias(calls int64, aligned bool) int64 {
	var total int64
	for i := range calls {
		switch {
		case aligned:
			total += 700
		case i < calls/4:
			total += 1000
		default:
			total += 600
		}
	}
	return total
}

func (s j904Design) levels(j, week, k int, aligned bool) (blocks, ms int64) {
	blocks, ms = 1000, 1000
	target := j < len(s.p.Targets)
	switch {
	case s.mode == "common":
		if week == 0 {
			blocks, ms = s.level, s.level
		}
		if j == len(s.p.Targets) {
			swing := int64(1 - 2*((k+week)%2))
			blocks += swing * 450
			ms -= swing * 300
		}
	case !target || s.mode == "mix":
	case s.metric == j904Time:
		ms = s.cost(week, k, aligned)
	default:
		blocks = s.cost(week, k, aligned)
	}
	return blocks, ms
}

func (s j904Design) reading(j, week, k int, aligned bool, at time.Time) Interval {
	calls := int64(16 + 32*j)
	if j < len(s.p.Targets) && s.mode == "mix" && week == 0 {
		calls = 64 - calls
	}
	b, ms := s.levels(j, week, k, aligned)
	total := calls * b
	if s.mode == "alias" && week == 0 && k == 0 && j < len(s.p.Targets) {
		total = j904Alias(calls, aligned)
	}
	return Interval{To: at, Calls: calls, Rows: calls, Blocks: total * s.prices[j],
		Ms: float64(calls*ms*s.prices[j]) / 1000}
}

// Generate the end-labelled source directly. Even the inactive cycles are explicit.
// Controls remain active across the entire gap. Each history spans over 28 days.
func (s j904Design) history(aligned bool) *Memory {
	first := s.slot.Add(-28*day + 8*time.Hour)
	last := s.slot.Add(day)
	count := int(last.Sub(first) / FixtureCycle)
	series := make(map[int64][]Interval)
	var stmts []Statement
	for j, id := range idsOf(s.p) {
		target := j < len(s.p.Targets)
		table := "sample.other"
		if target {
			table = s.p.Table
		}
		run := make([]Interval, count)
		for i := range run {
			at := first.Add(time.Duration(i+1) * FixtureCycle)
			run[i].To = at
			if !target {
				calls := int64(16 + 32*j)
				run[i] = Interval{To: at, Calls: calls, Rows: calls,
					Blocks: 1000 * calls * s.prices[j],
					Ms:     float64(calls * s.prices[j])}
			}
		}
		for week := range 4 {
			at := s.slot.Add(-time.Duration(week) * 7 * day)
			index := int(at.Sub(first)/FixtureCycle) - 1
			for k := range s.n {
				run[index+k] = s.reading(j, week, k, aligned, run[index+k].To)
			}
		}
		var sum int64
		for _, iv := range run {
			sum += iv.Calls
		}
		stmts = append(stmts, Statement{QueryID: id, Tables: []string{table}, Calls: sum})
		series[id] = run
	}
	return NewMemory("weekly", first, stmts, nil, series, nil)
}

func (s j904Design) observe(t *testing.T, h *Memory) trialPair {
	t.Helper()
	plan := trialChoose(t, h, s.p)
	trialWantSlot(t, plan, s.slot, time.Duration(s.n)*FixtureCycle)
	if len(plan.Previous) != 3 {
		t.Fatalf("missing or extra reference slots %v", plan.Previous)
	}
	for j, id := range s.p.Targets {
		share := 1.0
		if len(s.p.Targets) == 2 {
			share = []float64{0.25, 0.75}[j]
		}
		if plan.Weights[id] != share {
			t.Fatalf("target %d lost its pre-action weight of %g", id, share)
		}
	}
	for i, at := range plan.Previous {
		if !at.Equal(s.slot.Add(time.Duration(i-3) * 7 * day)) {
			t.Fatalf("wrong reference week %v", at)
		}
	}
	got := trialObserve(t, plan, h, assumedMechanism{})
	if got.Excluded {
		t.Fatalf("no resets were generated, lost draw %+v", got)
	}
	j904Audit(t, s.p, plan, got)
	return got
}

// Check what the observer actually receives, including the two endpoints and
// every control. The label of the change must be strictly away from the action.
func (s j904Design) verifyTwins(t *testing.T, shifted, clean *Memory) {
	t.Helper()
	w, k := s.edge()
	edge := s.slot.Add(-time.Duration(w)*7*day + time.Duration(k)*FixtureCycle)
	if s.prior && !edge.Before(s.p.At) || !s.prior && !edge.Add(-FixtureCycle).After(s.p.At) {
		t.Fatalf("invalid relation between edge %v and action %v", edge, s.p.At)
	}
	for j, id := range idsOf(s.p) {
		a, b := shifted.Intervals(id), clean.Intervals(id)
		if len(a) == 0 || len(a) != len(b) {
			t.Fatalf("query %d mismatched coverage", id)
		}
		if j >= len(s.p.Targets) || s.mode == "alias" {
			if !slices.Equal(a, b) {
				t.Fatalf("query %d should have identical counters", id)
			}
			continue
		}
		i := int(edge.Sub(shifted.first)/FixtureCycle) - 1
		if !slices.Equal(a[:i], b[:i]) || !slices.Equal(a[i+1:], b[i+1:]) {
			t.Fatalf("query %d changed away from the designated edge", id)
		}
		s.verifyEdge(t, j, a[i], b[i], edge)
	}
}

func (s j904Design) verifyEdge(t *testing.T, j int, a, b Interval, edge time.Time) {
	t.Helper()
	old, next := int64(1000), s.level
	if s.prior {
		old, next = next, old
	}
	changed := a.Calls / 4
	if s.mode == "whole" {
		changed = a.Calls
	}
	x := (old*changed + next*(a.Calls-changed)) * s.prices[j]
	y := next * a.Calls * s.prices[j]
	if a.To != edge || a.To != b.To || a.Calls%4 != 0 || a.Calls != b.Calls ||
		a.Rows != b.Rows || a == b {
		t.Fatalf("bad edge or missing change %+v %+v", a, b)
	}
	if s.metric == j904Time {
		if a.Blocks != b.Blocks || a.Ms != float64(x)/1000 || b.Ms != float64(y)/1000 {
			t.Fatalf("bad time levels %+v %+v", a, b)
		}
	} else if a.Ms != b.Ms || a.Blocks != x || b.Blocks != y {
		t.Fatalf("bad block levels %+v %+v", a, b)
	}
	if x == y || (s.mode != "whole" && (s.level-1000)*(s.level-1000) <= 16*s.noise*s.noise) {
		t.Fatal("edge is indistinguishable within the generator's noise support")
	}
}

func TestWeeklyJudge904Confounders(t *testing.T) {
	for _, spec := range []struct {
		mode string
		seed uint64
	}{
		{"common", 2000634760},
		{"mix", 2042037789},
	} {
		t.Run(spec.mode, func(t *testing.T) {
			t.Parallel()
			var counts j904Counts
			t.Logf("mode=%s seed=%d", spec.mode, spec.seed)
			for i := range j904N {
				s := j904Draw(spec.mode, spec.seed, false, i)
				h := s.history(true)
				got := s.observe(t, h)
				raw, inj := got.Null.Outcome, got.Injected.Outcome
				fp := falsePositive(raw) && counts.improved+counts.regressed == 0
				miss := inj != verify.OutcomeImproved && counts.detected == counts.n
				if fp || miss {
					t.Logf("first_false=%t first_miss=%t i=%d %+v %+v",
						fp, miss, i, s, got)
					j904Repeat(t, h, s.p, got)
				}
				counts.record(got.Excluded, raw, inj)
			}
			counts.report(t, spec.mode)
			if counts.n != j904N || counts.fails() {
				t.Error("placebo outside 2 and 90 percent bars")
			}
		})
	}
}

func TestWeeklyJudge904Indistinguishable(t *testing.T) {
	const seed = 2406294562
	var improved, different int
	for i := range j904N {
		s := j904Draw("alias", seed, false, i)
		late, clean := s.history(false), s.history(true)
		s.verifyTwins(t, late, clean)
		a, b := s.observe(t, late), s.observe(t, clean)
		if a != b {
			if different == 0 {
				t.Logf("first disagreement i=%d %+v vs %+v", i, a, b)
			}
			different++
		}
		if b.Null.Outcome == verify.OutcomeImproved {
			improved++
		} else if improved == i {
			t.Logf("first clean miss i=%d design=%+v pair=%+v", i, s, b)
			j904Repeat(t, clean, s.p, b)
		}
	}
	t.Logf("seed=%d equal-input disagreement=%s sustained and hidden gain=%s Wilson95 percent",
		seed, j904Rate(different, j904N), j904Rate(improved, j904N))
	if different != 0 {
		t.Error("same counters yield different observations")
	}
	if 100*improved < 90*j904N {
		t.Error("under 90 percent detection on gains with identical mixed counterparts")
	}
}
