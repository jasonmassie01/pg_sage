package backtest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/verify"
)

// Sentinel fixtures are separate from the rate denominators. Start from an
// unambiguous win, then change one fact. All observations use the same adapter.
func sentinel327(t *testing.T) tape327 {
	t.Helper()
	x := family327{"level", 21}.tape(t)
	drop := x.fill(t, first327+2400)
	for i, iv := range x.next {
		x.next[i] = cheap327(iv, drop)
	}
	return x
}

func (x tape327) disturb(t *testing.T, name string) {
	t.Helper()
	switch name {
	case "action_inside", "action_exact":
		// The action time was fixed before choosing the slot.
	case "late_label":
		x.next[0].To = x.next[0].To.Add(time.Nanosecond)
	case "edited_prior":
		x.prior[x.n/2].Blocks++
	case "idle_control":
		trialIdle(&x.job(t, 0, x.p.Controls[2])[2])
	case "new_execution":
		x.h.Acts = []Action{{At: trialSlot().Add(-time.Minute), Tables: []string{x.p.Table}}}
	case "missing_time":
		x.next[x.n-1].Ms = 0
	case "time_mix":
		for i := range x.next {
			x.next[i].Ms *= .75
		}
		x.next[0].Ms = 6.4 * float64(x.next[0].Calls)
	default:
		t.Fatalf("unrecognized sentinel %q", name)
	}
}

func TestWeeklyJudge327Timing(t *testing.T) {
	for _, name := range []string{"action_exact", "action_inside", "late_label", "edited_prior",
		"idle_control", "new_execution", "missing_time", "time_mix"} {
		t.Run(name, func(t *testing.T) {
			x := sentinel327(t)
			if name == "action_exact" || name == "action_inside" {
				x.p.At = trialSlot().Add(-FixtureCycle)
				if name == "action_inside" {
					x.p.At = x.p.At.Add(time.Nanosecond)
				}
			}
			plan := trialChoose(t, x.h, x.p)
			trialWantSlot(t, plan, trialSlot(), time.Duration(x.n)*FixtureCycle)
			x.disturb(t, name)
			proof := &trialProof{p: x.p, gate: verify.Mechanism{Counted: x.p.Targets}}
			got := trialObserve(t, plan, x.h, proof)
			t.Logf("proof_reads=%d pair=%+v", proof.calls, got)
			if name == "action_exact" {
				if proof.calls != 1 || got.Excluded || got.Null.Outcome != verify.OutcomeImproved ||
					got.Injected.Outcome != verify.OutcomeImproved {
					t.Fatalf("exactly aligned gain lost: %+v", got)
				}
				return
			}
			trialAbstention(t, got)
			if proof.calls != 0 || got.Null.Looks != 0 || got.Injected.Looks != 0 {
				t.Fatalf("uncertain evidence consumed a comparison: %+v", got)
			}
		})
	}
}

func TestWeeklyJudge327Source(t *testing.T) {
	x := sentinel327(t)
	plan := trialChoose(t, x.h, x.p)
	ctx := context.Background()
	if got, err := plan.Observe(ctx, nil, assumedMechanism{}); err == nil || got != (trialPair{}) {
		t.Fatalf("missing history returned %+v, err=%v", got, err)
	}
	cause := errors.New("independent evidence unavailable")
	proof := &trialProof{p: x.p, err: cause}
	got, err := plan.Observe(ctx, x.h, proof)
	if !errors.Is(err, cause) || proof.calls != 1 || got != (trialPair{}) {
		t.Fatalf("proof_reads=%d got=%+v err=%v", proof.calls, got, err)
	}
	want := trialObserve(t, plan, x.h, assumedMechanism{})
	if want.Excluded || want.Null.Outcome != verify.OutcomeImproved {
		t.Fatalf("recovered source did not establish the aligned change: %+v", want)
	}
	for _, name := range []string{"first_reader", "second_reader"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if pair := trialObserve(t, plan, x.h, assumedMechanism{}); pair != want {
				t.Fatalf("shared reader got %+v, want %+v", pair, want)
			}
		})
	}
}
