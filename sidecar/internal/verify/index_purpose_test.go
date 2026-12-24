package verify

import (
	"errors"
	"testing"
	"time"
)

// These cases exercise only the pure decision. Watch persistence and the
// executor's response have separate database tests.
func TestIndexPurpose_HoldingMeasures(t *testing.T) {
	now := time.Now()
	e := &Engine{options: DefaultOptions()}
	e.options.Now = func() time.Time { return now }
	state := WatchState{ExecutedAt: now.Add(-time.Hour), Window: time.Hour,
		Criterion: Criterion{Purpose: "performance", TargetIDs: []int64{1}, HardMax: time.Hour,
			MinGainPct: 20, RegressPct: 15, WriteImpactPct: 20}}
	measure := func(us int) map[int64]Measurement {
		return map[int64]Measurement{1: {Samples: 6000, Buckets: 12,
			AverageLatency: time.Duration(us) * time.Microsecond, StdErr: 1}}
	}
	for _, c := range []struct {
		purpose       string
		before, after int
		keep          bool
		outcome       string
	}{
		{"performance", 100000, 88000, true, OutcomeNeutral},
		{"performance", 100000, 200000, false, OutcomeRegressed},
		{"performance", 50, 60, true, OutcomeInsufficient},
		{"performance", 500000, 1000, true, OutcomeImproved},
		{"foreign_key", 100000, 200000, true, OutcomeRegressed},
	} {
		state.Criterion.Purpose = c.purpose
		v := e.decide(state, observations{indexValid: true, before: measure(c.before),
			after: measure(c.after)})
		if v.Retain != c.keep || v.Revert == c.keep || v.Outcome != c.outcome {
			t.Errorf("%+v got %+v", c, v)
		}
	}
	if v := e.decide(state, observations{}); !v.Revert || v.Retain || v.Reason != "invalid_index" {
		t.Fatalf("unusable FK = %+v", v)
	}
	if v := e.decide(state, observations{indexValid: true}); !v.Retain ||
		v.Outcome != OutcomeInsufficient {
		t.Fatalf("no workload = %+v", v)
	}
	v := e.retryVerdict(t.Context(), state, errors.New("read failed"))
	if !v.Retain || v.Revert || v.Outcome != OutcomeUnverifiable {
		t.Fatalf("deadline=%+v", v)
	}
}

func TestIndexPurpose_HourlyFloor(t *testing.T) {
	now := time.Now()
	state := WatchState{ExecutedAt: now.Add(-time.Hour), Criterion: Criterion{
		Purpose: "performance", TargetIDs: []int64{1}}}
	obs := observations{before: map[int64]Measurement{1: {AverageLatency: time.Millisecond}},
		after: map[int64]Measurement{1: {AverageLatency: 2 * time.Millisecond, Samples: 3599}}}
	if got := indexTargets(state, obs, now); len(got) != 0 {
		t.Fatalf("below threshold = %v", got)
	}
	obs.after[1] = Measurement{AverageLatency: 2 * time.Millisecond, Samples: 3600}
	if got := indexTargets(state, obs, now); len(got) != 1 || got[0] != 1 {
		t.Fatalf("at threshold=%v", got)
	}
	state.Criterion.Purpose = ""
	if got := indexTargets(state, obs, now.Add(time.Hour)); len(got) != 1 {
		t.Fatalf("another type changed targets: %v", got)
	}
}

func TestIndexPurpose_SeventyTwoHourWatch(t *testing.T) {
	for _, unavailable := range []bool{false, true} {
		source := newFakeObservationSource()
		source.before = nil
		source.after = nil
		if unavailable {
			source.queryErr = errObservation
		}
		state := newMemoryStateStore()
		request := successfulWatchRequest("foreign-key")
		request.Criterion.TargetIDs = nil
		request.Criterion.Purpose = PurposeForeignKey
		request.Criterion.Window = 72 * time.Hour
		request.ExecutedAt = testVerificationNow().Add(-request.Criterion.Window)
		source.executedAt = request.ExecutedAt
		v, err := newTestEngine(t, source, state).Watch(t.Context(), request)
		want := OutcomeInsufficient
		if unavailable {
			want = OutcomeUnverifiable
		}
		if err != nil || v.Revert || !v.Retain || v.Outcome != want {
			t.Fatalf("unavailable=%v verdict=%+v err=%v", unavailable, v, err)
		}
		saved, err := state.Get(t.Context(), request.ID)
		if err != nil || !saved.Completed || saved.Criterion.Purpose != PurposeForeignKey {
			t.Fatalf("durable FK verdict = %+v %v", saved, err)
		}
	}
}

func TestIndexPurpose_ExplicitV2RespectsHoldingRule(t *testing.T) {
	state := WatchState{Window: time.Hour, Criterion: Criterion{Purpose: PurposePerformance}}
	v := v2Insufficient(state, Look{Final: true}, "too noisy")
	got := keepUnprovenIndex(state.Criterion, v)
	if got.Revert || !got.Retain || got.Outcome != OutcomeInsufficient {
		t.Fatalf("retained v2 verdict=%+v", got)
	}
}
