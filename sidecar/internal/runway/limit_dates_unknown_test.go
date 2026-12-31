package runway

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/sre/probes"
)

// Samples and date formatting are stateless. Native version checks are in probes.
func TestLimitDatesUnknownVersion(t *testing.T) {
	for _, v := range []float64{0, math.NaN(), 123, math.Inf(1)} {
		x := xidReading(2060000000, 2e8)
		x.ServerVersion = v
		samples := BuildSamples(Snapshot{XID: x}, testOptions())
		for _, s := range samples {
			if !math.IsNaN(s.Limit) {
				t.Errorf("server %v produced %s limit %g", v, s.Kind, s.Limit)
			}
		}
	}
}

func TestLimitDatesUpperEstimate(t *testing.T) {
	e := MXMemberEstimate{MXControl: MXControl{CheckpointAt: evalAt}, Members: 980,
		StdErr: 12, Live: 120, Sampled: 60, Status: MXMeasured}
	l := mxLimits{safe: 1000, hard: 2000}
	f := mxFinding(e, mxRunway(e, 1, true, l), l, clusterScope{})
	if !strings.Contains(f.Title, "may") || !strings.Contains(f.Recommendation, "upper") ||
		strings.Contains(f.Title, "past the") || f.Detail["projected_limit_at"] != nil ||
		f.Detail["projected_hard_limit_at"] != "2026-10-01T12:16:36Z" {
		t.Errorf("uncertain crossing presented as measured: %s %s", f.Title, f.Recommendation)
	}
}

func TestLimitDatesInvalidProjection(t *testing.T) {
	for _, sec := range []float64{0, -1, 1e30, math.NaN(), math.Inf(1)} {
		if got := probes.ProjectedLimit(evalAt, sec); got != "" {
			t.Errorf("interval %g yielded %s", sec, got)
		}
	}
	if got := probes.ProjectedLimit(time.Time{}, 1); got != "" {
		t.Errorf("missing clock yielded %s", got)
	}
}
