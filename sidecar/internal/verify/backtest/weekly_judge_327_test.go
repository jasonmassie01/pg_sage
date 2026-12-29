package backtest

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/verify"
)

const (
	first327 uint64 = 3_896_604_307
	size327         = 200
)

// I and U stay in the denominator even when an evidence check withheld both arms.
func outcome327(t *testing.T, d trialDecision) byte {
	t.Helper()
	switch d.Outcome {
	case verify.OutcomeImproved:
		return 'G'
	case verify.OutcomeRegressed:
		return 'R'
	case verify.OutcomeNeutral:
		return 'N'
	case verify.OutcomeInsufficient:
		return 'I'
	case verify.OutcomeUnverifiable:
		return 'U'
	default:
		t.Fatalf("unrecognized outcome %+v", d)
		return '?'
	}
}

type score327 struct {
	original, weekly []byte
	firstMiss        bool
}

func (s *score327) add(t *testing.T, seed uint64, x tape327, label string,
	wantGain bool, before, after trialDecision) {
	t.Helper()
	s.original = append(s.original, outcome327(t, before))
	s.weekly = append(s.weekly, outcome327(t, after))
	bad := falsePositive(after.Outcome)
	if wantGain {
		bad = after.Outcome != verify.OutcomeImproved
	}
	if bad && !s.firstMiss {
		s.firstMiss = true
		t.Logf("first %s deviation seed=%d last=%+v first=%+v next=%+v decision=%+v",
			label, seed, x.prior[x.n-1], x.next[0], x.next[1], after)
	}
}

func count327(codes []byte, gain bool) int {
	n := 0
	for _, code := range codes {
		if code == 'G' || !gain && code == 'R' {
			n++
		}
	}
	return n
}

func rate327(k, n int) string {
	return fmt.Sprintf("%d/%d (%.2f%%) Wilson95=[%.2f%%,%.2f%%]", k, n, 100*ratio(k, n),
		100*(1-WilsonUpper(n-k, n)), 100*WilsonUpper(k, n))
}

func (s score327) report(t *testing.T, label string, gain bool) {
	t.Helper()
	n := len(s.weekly)
	if n != size327 || len(s.original) != n {
		t.Fatalf("%s denominator changed: %d ordinary vs %d weekly", label, len(s.original), n)
	}
	a, b := count327(s.original, gain), count327(s.weekly, gain)
	metric := "false"
	if gain {
		metric = "detected"
	}
	t.Logf("%s %s ordinary=%s weekly=%s", label, metric, rate327(a, n), rate327(b, n))
	t.Logf("%s ordinary=%s weekly=%s", label, s.original, s.weekly)
	if gain && 100*b < 90*n || !gain && 100*b > 2*n {
		t.Errorf("%s %s %d/%d outside >=90%% detection, <=2%% false", label, metric, b, n)
	}
}

func (x tape327) observe(t *testing.T, seed uint64) (trialPair, trialPair) {
	t.Helper()
	base, err := trialOriginal(context.Background(), x.h, x.p, FixtureCycle)
	if err != nil {
		t.Fatalf("seed %d ordinary plan: %v", seed, err)
	}
	before := trialObserve(t, base, x.h, assumedMechanism{})
	plan := trialChoose(t, x.h, x.p)
	trialWantSlot(t, plan, trialSlot(), time.Duration(x.n)*FixtureCycle)
	if len(plan.Previous) != 3 || plan.Weights[x.p.Targets[0]] != 1 {
		t.Fatalf("seed %d lost references or changed weight: %+v", seed, plan)
	}
	for i, at := range plan.Previous {
		if !at.Equal(trialSlot().Add(-time.Duration(3-i) * trialWeek)) {
			t.Fatalf("seed %d wrong reference %d: %v", seed, i, at)
		}
	}
	after := trialObserve(t, plan, x.h, assumedMechanism{})
	if after.Excluded || before.Excluded {
		t.Fatalf("seed %d unexpected exclusion: ordinary=%+v weekly=%+v", seed, before, after)
	}
	for _, d := range []trialDecision{after.Null, after.Injected} {
		if inconclusive(d.Outcome) && d.Reason == "" {
			t.Fatalf("seed %d unexplained abstention: %+v", seed, d)
		}
		if !inconclusive(d.Outcome) || d.Looks != 0 {
			trialMeasured(t, d, plan.End.Sub(x.p.At))
			if d.PostBuckets != x.n || d.RefBuckets != 3*x.n || d.Weeks != 3 {
				t.Fatalf("seed %d changed measurement window: %+v", seed, d)
			}
		}
	}
	return before, after
}

type ledger327 struct {
	placebo, injected, aligned, prior, later score327
}

func (l *ledger327) compare(t *testing.T, x tape327, seed uint64) {
	t.Helper()
	drop := x.fill(t, seed)
	x.truth(t, seed, false)
	before, after := x.observe(t, seed)
	l.placebo.add(t, seed, x, "placebo", false, before.Null, after.Null)
	l.injected.add(t, seed, x, "injected", true, before.Injected, after.Injected)

	// Install a true step in the source counters, independently of the replay injection.
	oldFirst := x.next[0]
	for i, iv := range x.next {
		x.next[i] = cheap327(iv, drop)
	}
	x.truth(t, seed, true)
	before, after = x.observe(t, seed)
	l.aligned.add(t, seed, x, "aligned", true, before.Null, after.Null)

	// The step started before the action. Only the last prior reading changes.
	last := x.prior[x.n-1]
	mix327(t, x.prior, x.n-1, cheap327(last, drop), seed)
	before, after = x.observe(t, seed)
	l.prior.add(t, seed, x, "early", false, before.Null, after.Null)
	x.prior[x.n-1] = last

	// A separate step started after the action. Only the first new reading changes.
	mix327(t, x.next, 0, oldFirst, seed)
	before, after = x.observe(t, seed)
	l.later.add(t, seed, x, "late", false, before.Null, after.Null)
}

func TestWeeklyJudge327(t *testing.T) {
	families := []family327{
		{"level", 21}, {"bell", 24}, {"persistent", 25},
		{"settled", 23}, {"common", 18}, {"multi", 16},
	}
	for panel, name := range []string{"initial", "repeat"} {
		for j, family := range families {
			t.Run(name+"/"+family.name, func(t *testing.T) {
				first := first327 + uint64((panel*len(families)+j)*size327)
				t.Logf("seed=%d..%d width=%d", first, first+size327-1, family.n)
				x := family.tape(t)
				var l ledger327
				for offset := range size327 {
					l.compare(t, x, first+uint64(offset))
				}
				l.placebo.report(t, "placebo", false)
				l.injected.report(t, "injected", true)
				l.aligned.report(t, "aligned", true)
				l.prior.report(t, "early", false)
				l.later.report(t, "late", false)
			})
		}
	}
}
