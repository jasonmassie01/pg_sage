package causal

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/sre/probes"
)

// The diagnosis is pure and consumes ordered, immutable samples.
func TestSignalPG19IncompleteWaitDiagnosis(t *testing.T) {
	quiet := []wait{cpu(22)}
	busy := []wait{{"Buffer", "BufferShared", 0, 8}, cpu(14)}
	for _, tc := range []struct {
		label   string
		obs     []Observation
		clipped int
	}{
		{"hidden waits", samples(quiet, quiet), 2},
		{"visible subset", samples(busy, busy), 2},
		{"one clipped sample", samples(quiet, quiet, quiet), 1},
	} {
		t.Run(tc.label, func(t *testing.T) {
			for i := 0; i < tc.clipped; i++ {
				tc.obs[i].Result.Truncated = true
			}
			d := DiagnoseLWLock(tc.obs)
			wantInconclusive(t, d)
			wantMissing(t, d, probes.LWLockWaits, "truncated_sample")
			if statusOf(d, BufferContention) == StatusRuledOut {
				t.Fatalf("incomplete readings ruled out buffer contention: %+v", d)
			}
		})
	}
}

func TestSignalPG19PinWaitObservationScope(t *testing.T) {
	pin := []wait{{"Buffer", "BufferCleanup", 0, 24}, cpu(6)}
	d := DiagnoseLWLock(samples(pin, pin))
	wantInconclusive(t, d)
	wantStatus(t, d, BufferContention, StatusRuledOut)
	wantFact(t, d.Observed, "L2", "buffer content locks")
}
