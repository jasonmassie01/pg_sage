package changeplan

import (
	"context"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/verify"
)

// minuteWindow has one bucket per minute of span starting at start, with
// calls in the first active minutes only. Per call: ms and 10 blocks.
func minuteWindow(start time.Time, span, active int, ms float64) verify.CounterWindow {
	series := verify.Series{101: []verify.Bucket{}}
	for i := range span {
		b := verify.Bucket{Start: start.Add(time.Duration(i) * time.Minute)}
		if i < active {
			b.Calls, b.TotalMs, b.Blocks = 14, 14*ms, 140
		}
		series[101] = append(series[101], b)
	}
	return verify.CounterWindow{Series: series}
}

// pilotWatch is the review pilot's watch: mean duration down, blocks
// protected, 30 calls and an explicit sample count fixed before approval.
func pilotWatch(cut time.Time, deadline int) Step {
	s := chain(1, 101).Steps[0]
	s.Metric, s.ExpectedPct = MetricTimePerCall, nil
	s.Guardrails = []Guardrail{{Metric: MetricBlocksPerCall, MaxRegressPct: 10}}
	s.MinEvidence = MinEvidence{MinCalls: 30, MinSamples: (min(30, deadline) + 1) / 2}
	s.DeadlineMinutes = deadline
	s.Runtime.ExecutedAt = &cut
	return s
}

// A window holds one sample per minute. A statement that skips a minute,
// or a missed collector cycle, must not void a real improvement, and a
// deadline shorter than the sample floor must still be judgeable.
func TestMeasureTargetsSampleFloorFitsTheWindow(t *testing.T) {
	cut := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name                    string
		deadline, before, quiet int
		want                    string
	}{
		{"one quiet minute", 60, 30, 1, "improved"},
		{"half the minutes", 60, 30, 15, "improved"},
		{"most minutes quiet", 60, 30, 16, "insufficient_evidence"},
		{"twenty minute deadline", 20, 20, 0, "improved"},
		{"twenty minute deadline sparse", 20, 20, 11, "insufficient_evidence"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			span := min(30, tc.deadline)
			from := cut.Add(-time.Duration(span) * time.Minute)
			c := stepCounters{cut: cut,
				before: minuteWindow(from, span, tc.before, 10),
				after:  minuteWindow(cut, span, span-tc.quiet, 5)}
			s := pilotWatch(cut, tc.deadline)
			got, err := measureTargets(context.Background(), c, s, cut.Add(time.Duration(span)*time.Minute))
			if err != nil || got.Verdict != tc.want {
				t.Fatalf("verdict %q (want %q): %+v %v", got.Verdict, tc.want, got.Detail, err)
			}
		})
	}
}

// An approved sparse watch still waits until the full window has elapsed.
// While it is open, the watch waits for the configured floor, so it never
// judges 30 minutes before the change against 16 after it.
func TestMeasureTargetsWaitsForTheFullWindow(t *testing.T) {
	cut := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name                 string
		minutes, quiet, read int
		want                 string
	}{
		{"mid window, all active", 16, 0, 16, ""},
		{"mid window, one minute short", 29, 0, 29, ""},
		{"window closed, one quiet minute", 30, 1, 30, "improved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := stepCounters{cut: cut,
				before: minuteWindow(cut.Add(-30*time.Minute), 30, 30, 10),
				after:  minuteWindow(cut, tc.minutes, tc.minutes-tc.quiet, 5)}
			now := cut.Add(time.Duration(tc.read) * time.Minute)
			got, err := measureTargets(context.Background(), c, pilotWatch(cut, 60), now)
			if err != nil || got.Verdict != tc.want {
				t.Fatalf("verdict %q (want %q): %+v %v", got.Verdict, tc.want, got.Detail, err)
			}
		})
	}
}
