package handoff

import (
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/review/coordinator"
)

// The handoff is a read-only value derived from one saved record. Database
// failure and concurrent measurements are exercised by the coordinator.
func TestSpecificComparisonGapsRequirePositiveEvidence(t *testing.T) {
	for _, tc := range []struct {
		why    string
		change func(*coordinator.Discovery)
	}{
		{"prior hour has 9 calls", func(d *coordinator.Discovery) { d.PriorCalls = 9 }},
		{"recent hour has 2 calls", func(d *coordinator.Discovery) { d.Calls = 2 }},
		{"no usable sample pair", func(d *coordinator.Discovery) { d.RecentPairs = 0 }},
		{"adjacent", func(d *coordinator.Discovery) { *d.To = d.To.AddDate(0, 0, 1) }},
	} {
		v := measured()
		tc.change(&v.Discovery)
		b := Build("sale", v, at)
		if b.Comparison != nil || !strings.Contains(strings.ToLower(b.Missing), tc.why) ||
			strings.Contains(b.Missing, "a reset occurred") {
			t.Errorf("expected %s, got %s", tc.why, b.Missing)
		}
	}
	v := measured()
	v.Discovery = coordinator.Discovery{}
	b := Build("sale", v, at)
	if !strings.Contains(b.Missing, "10") || strings.Contains(b.Missing, "0 calls") {
		t.Fatalf("treated missing as measured %+v", b)
	}
}

func TestFirstFailureNamesOnlyTrustedPhases(t *testing.T) {
	v := measured()
	v.State = "failed"
	v.Reason = "PRIVATE"
	v.Stages = []coordinator.Stage{{Name: "failure", State: "failed",
		Output: []byte(`{"phase":"discovery","error_class":"permission_denied"}`)}}
	b := Build("sale", v, at)
	if !strings.Contains(strings.ToLower(b.Heading), "query discovery") ||
		!strings.Contains(b.Detail, "permission") {
		t.Fatalf("hid failing step %+v", b)
	}
	v.Stages[0].Output = []byte(`{"phase":"PRIVATE","error_class":"PRIVATE"}`)
	if b = Build("sale", v, at); strings.Contains(b.Heading+b.Detail, "PRIVATE") {
		t.Fatalf("reflected untrusted phase %+v", b)
	}
}
