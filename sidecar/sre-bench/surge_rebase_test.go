package srebench

import (
	"testing"
	"time"
)

// investigatorSurgeRatio is the investigator's surge test (causal.surgeRatio):
// a WAL rate at least 3 times the average since the statistics reset.
const investigatorSurgeRatio = 3

// rebasedRatio is the investigator's surge ratio for a surge sized after a
// WAL statistics reset and a baseline window of background WAL at q
// bytes/s. The surge counts in its own average: at the last sample the
// average is (q*window + surge) / (window + span). The rate uses the widest
// span (surgeWindow) and the average the narrowest (one sample interval),
// the least favourable pair.
func rebasedRatio(t *testing.T, window time.Duration, q float64) float64 {
	t.Helper()
	mb, err := surgeMiB(64, q)
	if err != nil {
		t.Fatalf("surgeMiB(64, %.0f) after a rebase: %v", q, err)
	}
	surge := float64(mb) * (1 << 20)
	rate := surge / surgeWindow.Seconds()
	avg := (q*window.Seconds() + surge) / (window + sampleInterval).Seconds()
	return rate / avg
}

// After a rebase the surge is a surge to the investigator even though it
// is counted in the fresh average, for any background the baseline window
// accepts as quiet.
func TestRebasedSurgeClearsTheInvestigatorsRatio(t *testing.T) {
	for _, q := range []float64{0, 0.5 * (1 << 20), quietWALRate * (1 - 1e-9)} {
		if r := rebasedRatio(t, walBaselineWindow, q); r < investigatorSurgeRatio {
			t.Errorf("background %.0f bytes/s: surge ratio %.2f after a %s baseline, "+
				"want at least %d", q, r, walBaselineWindow, investigatorSurgeRatio)
		}
	}
}

// The baseline window is load-bearing: right after a reset the surge
// dominates its own average and is no surge.
func TestShortBaselineLeavesNoSurge(t *testing.T) {
	for _, q := range []float64{0, quietWALRate * (1 - 1e-9)} {
		if r := rebasedRatio(t, 10*time.Second, q); r >= investigatorSurgeRatio {
			t.Errorf("background %.0f bytes/s: surge ratio %.2f after 10s, want under %d",
				q, r, investigatorSurgeRatio)
		}
	}
}

// No concurrent access tests: rebasedRatio and surgeMiB are pure.
