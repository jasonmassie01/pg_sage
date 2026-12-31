package runway

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/sre/probes"
)

// Table-free copies of the sample and its current catalog reading.
func TestLimitDatesChangedBound(t *testing.T) {
	tr := trend(probes.RunwaySequence, "ticket", 15, 14*24*time.Hour, 800, 1000, 4, 1)
	for _, sign := range []float64{1, -1} {
		s := probes.SequenceRunway{Sequence: tr.Subject, Increment: sign,
			LastValue: sign * tr.LastValue, Limit: sign * 1200, MinValue: -1200, MaxValue: 1200}
		r := dateRunway(t, tr, s)
		if !strings.Contains(r.Title, "changed") || !strings.Contains(r.Recommendation, "sample") ||
			r.Detail["projected_limit_at"] != nil || r.Detail["seconds_to_limit"] != nil ||
			!math.IsNaN(r.SecondsToLimit) {
			t.Errorf("earlier bound still presented as current: %+v", r)
		}
	}
}

func TestLimitDatesLastStride(t *testing.T) {
	tr := trend(probes.RunwaySequence, "ticket", 15, 14*24*time.Hour, 99, 100, 0.001, 1)
	s := probes.SequenceRunway{Sequence: tr.Subject, Increment: 2, LastValue: 99, Limit: 100,
		MaxValue: 100, TypeMax: 32767, OwnerTypeMax: 32767}
	r := dateRunway(t, tr, s)
	if r.Detail["projected_limit_at"] != nil || r.SecondsToLimit != 0 ||
		!strings.Contains(r.Recommendation, "increment") {
		t.Fatalf("next increment cannot fit: %+v", r)
	}
	s.LastValue, tr.LastValue = 98, 98
	r = dateRunway(t, tr, s)
	checkLimit(t, r, "2026-10-01T12:33:20Z", "MAXVALUE")
}
