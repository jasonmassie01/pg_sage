package runway

import (
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/sre/probes"
)

// Independent of the UI. Structured and visible bounds must agree even at zero.
func TestLimitDatesBoundName(t *testing.T) {
	for _, step := range []float64{-3, 3} {
		s := probes.SequenceRunway{Sequence: "ledger.ticket_seq", Increment: step,
			LastValue: -60, MinValue: -1000, MaxValue: 0, TypeMin: -32768,
			TypeMax: 32767, OwnerTypeMin: -32768, OwnerTypeMax: 32767}
		want := "MAXVALUE"
		if step < 0 {
			s.MinValue, s.MaxValue, s.LastValue = 0, 1000, 60
			want = "MINVALUE"
		}
		tr := trend(probes.RunwaySequence, s.Sequence, 96, 24*time.Hour, -60, 0, 0.5, 1)
		r := dateRunway(t, tr, s)
		checkLimit(t, r, "2026-10-01T12:02:00Z", want)
		if r.Detail["binding_limit"] != "explicit_"+strings.ToLower(want) {
			t.Errorf("step %g should identify %s, got %v", step, want, r.Detail["binding_limit"])
		}
	}
}
