package backtest

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/verify"
)

func trialAbstention(t *testing.T, pair trialPair) {
	t.Helper()
	if pair.Excluded {
		t.Fatalf("lost the draw instead of counting a miss: %+v", pair)
	}
	for _, d := range []trialDecision{pair.Null, pair.Injected} {
		if !inconclusive(d.Outcome) || d.Reason == "" {
			t.Fatalf("want an explained inconclusive decision on each arm: %+v", pair)
		}
	}
}

func trialWin(t *testing.T, pair trialPair, wait time.Duration, points int) {
	t.Helper()
	if pair.Null.Outcome != verify.OutcomeNeutral ||
		pair.Injected.Outcome != verify.OutcomeImproved || pair.Excluded {
		t.Fatalf("want neutral and improved on one usable draw: %+v", pair)
	}
	for _, d := range []trialDecision{pair.Null, pair.Injected} {
		trialMeasured(t, d, wait)
		if d.Weeks != 3 || d.PostBuckets != points || d.RefBuckets != 3*points ||
			d.PostCalls != int64(40*points) || d.RefCalls != int64(120*points) {
			t.Fatalf("want %d real points and 3 matching weekly samples per point: %+v",
				points, d)
		}
	}
}

func TestShadowComparison(t *testing.T) {
	slot := trialSlot()
	p := trialPlacebo(slot)
	h := trialSeries(p, slot, trialWidth)
	plan := trialChoose(t, h, p)
	before, err := replay(context.Background(), h, p, FixtureCycle)
	if err != nil || before.excluded || !inconclusive(before.v2) ||
		!inconclusive(before.v2Injected) {
		t.Fatalf("ordinary 72h replay did not miss this weekly gain: %+v err=%v", before, err)
	}
	pair := trialObserve(t, plan, h, assumedMechanism{})
	trialWin(t, pair, trialLead+trialWidth, 24)
	trialWantSlot(t, plan, slot, trialWidth)
	for k := 1; k <= 3; k++ {
		if !slices.Contains(plan.Previous, slot.Add(-time.Duration(k)*trialWeek)) {
			t.Fatalf("missing reference week %d in %v", k, plan.Previous)
		}
	}
	again := trialObserve(t, plan, h, assumedMechanism{})
	if again != pair {
		t.Fatalf("second observation changed the verdict, evidence or alpha: %+v vs %+v",
			pair, again)
	}
}

func TestShadowIndependentReaders(t *testing.T) {
	p := trialPlacebo(trialSlot())
	h := trialSeries(p, trialSlot(), trialWidth)
	for _, name := range []string{"reader_a", "reader_b"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := trialChoose(t, h, p)
			pair := trialObserve(t, plan, h, assumedMechanism{})
			trialWin(t, pair, trialLead+trialWidth, 24)
		})
	}
}

func TestShadowEvidenceGaps(t *testing.T) {
	for _, name := range []string{
		"unobserved_tail", "moved_slot", "one_missing_cycle", "lost_silence", "silent_target",
		"target_vanished", "two_controls", "zero_controls", "unknown_time",
		"reset_while_waiting", "reset_between_references", "reset_in_slot",
		"same_table_change", "unknown_scope_change", "undo", "target_break", "control_break",
	} {
		t.Run(name, func(t *testing.T) {
			slot := trialSlot()
			p := trialPlacebo(slot)
			h := trialSeries(p, slot, trialWidth)
			plan := trialChoose(t, h, p)
			trialDamage(t, name, h, p, slot)
			pair := trialObserve(t, plan, h, assumedMechanism{})
			trialAbstention(t, pair)
			trialWantSlot(t, plan, slot, trialWidth)
			if name == "unobserved_tail" && (pair.Null.Looks != 0 || pair.Injected.Looks != 0) {
				t.Fatalf("spent a look on an incomplete history: %+v", pair)
			}
		})
	}
}

func trialDamage(t *testing.T, name string, h *Memory, p Placebo, slot time.Time) {
	t.Helper()
	end := slot.Add(trialWidth)
	switch name {
	case "unobserved_tail":
		h.last = end.Add(-FixtureCycle)
		for _, id := range idsOf(p) {
			h.ivs[id] = in(h.ivs[id], h.first, end)
		}
	case "moved_slot":
		trialEdit(h, p.Targets, slot, end, trialIdle)
		trialEdit(h, p.Targets, end, end.Add(trialWidth), trialActive)
	case "one_missing_cycle", "lost_silence":
		id := p.Targets[0]
		missing := slot.Add(time.Hour)
		if name == "lost_silence" {
			missing = slot.Add(-day)
		}
		h.ivs[id] = slices.DeleteFunc(h.ivs[id], func(iv Interval) bool {
			return iv.To.Equal(missing)
		})
	case "silent_target":
		trialEdit(h, p.Targets[:1], slot, end, trialIdle)
	case "target_vanished":
		id := p.Targets[1]
		h.ivs[id] = in(h.ivs[id], h.first, p.At)
	case "two_controls":
		trialEdit(h, p.Controls[:1], slot, end, trialIdle)
	case "zero_controls":
		trialEdit(h, p.Controls, slot, end, trialIdle)
	case "unknown_time":
		trialEdit(h, p.Targets, slot, end, func(iv *Interval) { iv.Ms = 0 })
	case "reset_while_waiting", "reset_between_references", "reset_in_slot":
		at := map[string]time.Time{
			"reset_while_waiting": slot.Add(-day), "reset_in_slot": slot.Add(time.Hour),
			"reset_between_references": slot.Add(-2*trialWeek + day),
		}
		h.breaks = []time.Time{at[name]}
	case "same_table_change", "unknown_scope_change", "undo":
		trialIntervention(h, p, slot, name)
	case "target_break", "control_break":
		ids := p.Targets
		if name == "control_break" {
			ids = p.Controls
		}
		trialEdit(h, ids, slot.Add(time.Hour), end, func(iv *Interval) { iv.Blocks /= 5 })
	default:
		t.Fatalf("unknown damage case %s", name)
	}
}

func trialIntervention(h *Memory, p Placebo, slot time.Time, name string) {
	action := Action{At: slot.Add(-time.Hour), Tables: []string{p.Table}}
	if name == "unknown_scope_change" {
		action.Tables = nil
	}
	if name == "undo" {
		// History records an undo as another execution on this table.
		action.At = p.At.Add(FixtureCycle)
	}
	h.Acts = []Action{action}
}

func TestShadowThresholds(t *testing.T) {
	for _, tc := range []struct {
		name   string
		blocks int64
		want   string
	}{
		{"exact_gain", 80, verify.OutcomeImproved},
		{"below_gain", 81, verify.OutcomeNeutral},
		{"regress_boundary", 115, verify.OutcomeNeutral},
		{"above_regress", 116, verify.OutcomeRegressed},
		{"time_veto", 60, verify.OutcomeRegressed},
		{"control_shift", 70, verify.OutcomeNeutral},
		{"noisy_control", 100, verify.OutcomeNeutral},
		{"mix_shift", 100, verify.OutcomeNeutral},
	} {
		t.Run(tc.name, func(t *testing.T) {
			slot := trialSlot()
			p := trialPlacebo(slot)
			h := trialSeries(p, slot, trialWidth)
			plan := trialChoose(t, h, p)
			trialCosts(h, p, slot, tc.name, tc.blocks)
			got := trialObserve(t, plan, h, assumedMechanism{})
			// Exactly +15% cannot regress. Its CI can extend beyond the neutral range.
			edge := tc.name == "regress_boundary" && got.Null.Outcome == verify.OutcomeInsufficient &&
				got.Null.Reason != ""
			if got.Excluded || (got.Null.Outcome != tc.want && !edge) {
				t.Fatalf("observed cost change: want %s, got %+v", tc.want, got)
			}
			trialMeasured(t, got.Null, trialLead+trialWidth)
			if tc.name == "time_veto" && got.Injected.Outcome != verify.OutcomeRegressed {
				t.Fatalf("injected cost decrease masked the 40%% time regression: %+v", got)
			}
			if tc.name == "noisy_control" || tc.name == "control_shift" {
				trialWin(t, got, trialLead+trialWidth, 24)
			}
		})
	}
}

func trialCosts(h *Memory, p Placebo, slot time.Time, kind string, blocks int64) {
	end := slot.Add(trialWidth)
	trialEdit(h, p.Targets, slot, end, func(iv *Interval) {
		iv.Blocks = blocks * iv.Calls
		if kind == "time_veto" {
			iv.Ms *= 2
		}
	})
	switch kind {
	case "control_shift":
		trialEdit(h, p.Controls, slot, end, func(iv *Interval) { iv.Blocks = 70 * iv.Calls })
	case "noisy_control":
		trialEdit(h, p.Controls[:1], slot, end, func(iv *Interval) {
			if iv.To.Minute()%10 == 0 {
				iv.Blocks *= 10
			}
		})
	case "mix_shift":
		// A 70% gain on a 25% target is only 17.5% with frozen shares.
		trialEdit(h, p.Targets[:1], slot, end, func(iv *Interval) {
			iv.Calls, iv.Rows, iv.Blocks, iv.Ms = 300, 300, 9000, 3000
		})
	}
}

type trialProof struct {
	p     Placebo
	err   error
	gate  verify.Mechanism
	calls int
}

func (m *trialProof) CheckMechanism(_ context.Context, in verify.MechanismInput,
	until time.Time) (verify.Mechanism, error) {
	if !in.ExecutedAt.Equal(m.p.At) || !slices.Equal(in.Targets, m.p.Targets) ||
		in.Cycle != FixtureCycle || until.After(trialSlot().Add(trialWidth)) {
		return verify.Mechanism{}, errors.New("mechanism detached from the original action")
	}
	m.calls++
	return m.gate, m.err
}

func TestShadowIndependentProof(t *testing.T) {
	p := trialPlacebo(trialSlot())
	h := trialSeries(p, trialSlot(), trialWidth)
	for _, tc := range []struct {
		name string
		gate verify.Mechanism
	}{
		{"no_evidence", verify.Mechanism{}},
		{"unrelated", verify.Mechanism{Counted: []int64{p.Controls[0]}}},
		{"reverted", verify.Mechanism{Outcome: verify.OutcomeInsufficient, Reason: "reverted"}},
		{"unavailable", verify.MechanismUnavailable(errors.New("proof missing"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := trialChoose(t, h, p)
			proof := &trialProof{p: p, gate: tc.gate}
			pair := trialObserve(t, plan, h, proof)
			trialAbstention(t, pair)
			if proof.calls == 0 {
				t.Fatal("no independent mechanism check")
			}
		})
	}
}

func TestShadowProofAndControls(t *testing.T) {
	p := trialPlacebo(trialSlot())
	h := trialSeries(p, trialSlot(), trialWidth)
	plan := trialChoose(t, h, p)
	m := &trialProof{p: p, gate: verify.Mechanism{Counted: slices.Clone(p.Targets)}}
	got := trialObserve(t, plan, h, m)
	trialWin(t, got, trialLead+trialWidth, 24)
	if m.calls == 0 {
		t.Fatal("successful observation bypassed the supplied mechanism")
	}
	pair, err := plan.Observe(context.Background(), h, nil)
	if err == nil {
		trialAbstention(t, pair)
	} else if err.Error() == "" || pair.Injected.Outcome == verify.OutcomeImproved {
		t.Fatalf("absent mechanism: %+v %v", pair, err)
	}
	p.Controls = nil
	bare := trialChoose(t, h, p)
	pair = trialObserve(t, bare, h, assumedMechanism{})
	if pair.Excluded || !inconclusive(pair.Null.Outcome) || !inconclusive(pair.Injected.Outcome) {
		t.Fatalf("unsupported weekly comparison with no controls: %+v", pair)
	}
}

type trialFault struct {
	History
	cause error
}

func (f trialFault) Window(context.Context, []int64, time.Time, time.Time,
	time.Duration) (verify.CounterWindow, error) {
	return verify.CounterWindow{}, f.cause
}

func TestShadowReadFailures(t *testing.T) {
	ctx := context.Background()
	p := trialPlacebo(trialSlot())
	h := trialSeries(p, trialSlot(), trialWidth)
	cause := errors.New("source interrupted")
	fault := trialFault{History: h, cause: cause}
	if _, err := planTrial(ctx, fault, p, FixtureCycle); !errors.Is(err, cause) {
		t.Errorf("forecast lost the read error: %v", err)
	}
	plan := trialChoose(t, h, p)
	if _, err := plan.Observe(ctx, fault, assumedMechanism{}); !errors.Is(err, cause) {
		t.Errorf("post read lost the read error: %v", err)
	}
	proof := &trialProof{p: p, err: cause}
	if _, err := plan.Observe(ctx, h, proof); !errors.Is(err, cause) {
		t.Errorf("mechanism lost the read error: %v", err)
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := plan.Observe(stopped, h, assumedMechanism{}); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled comparison returned %v", err)
	}
}

func TestShadowInvalid(t *testing.T) {
	p := trialPlacebo(trialSlot())
	h := trialSeries(p, trialSlot(), trialWidth)
	for _, name := range []string{"nil", "clock", "cycle", "negative", "kind",
		"no_targets", "duplicate_target", "duplicate_control", "own_control"} {
		t.Run(name, func(t *testing.T) {
			in := trialPlacebo(trialSlot())
			var source History = h
			cycle := FixtureCycle
			switch name {
			case "nil":
				source = nil
			case "clock":
				in.At = time.Time{}
			case "cycle":
				cycle = 0
			case "negative":
				cycle = -FixtureCycle
			case "kind":
				in.Kind = "other"
			case "no_targets":
				in.Targets = nil
			case "duplicate_target":
				in.Targets[1] = in.Targets[0]
			case "duplicate_control":
				in.Controls[1] = in.Controls[0]
			case "own_control":
				in.Controls[0] = in.Targets[1]
			}
			got, err := planTrial(context.Background(), source, in, cycle)
			if err == nil || err.Error() == "" || got.Observe != nil {
				t.Fatalf("invalid %s returned a runnable plan or no explanation: %v", name, err)
			}
		})
	}
}
