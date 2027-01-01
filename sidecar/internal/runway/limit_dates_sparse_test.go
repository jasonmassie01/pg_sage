package runway

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/sre/probes"
)

// Two catalog shapes, the same historical series. No external state.
func TestLimitDatesMissingOrZero(t *testing.T) {
	tr := trend(probes.RunwaySequence, "public.seq", 12, time.Hour, -300, -100, 1, 1)
	s := probes.SequenceRunway{Sequence: tr.Subject, Increment: 1}
	r := dateRunway(t, tr, s)
	if r.Severity != SeverityCritical || r.SecondsToLimit != 200 ||
		r.Detail["projected_limit_at"] != "2026-10-01T12:03:20Z" ||
		r.Detail["binding_limit"] != nil {
		t.Errorf("lost measured trend to incomplete metadata: %+v", r)
	}
	s.MinValue, s.MaxValue, s.Limit, s.LastValue = -1000, 0, 0, -300
	r = dateRunway(t, tr, s)
	if r.Detail["projected_limit_at"] != nil || r.Detail["projection_unknown"] == nil {
		t.Errorf("ignored the observed change to a real zero bound: %+v", r)
	}
}
