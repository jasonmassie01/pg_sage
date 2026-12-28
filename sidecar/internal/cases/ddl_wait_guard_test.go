package cases

import (
	"math"
	"strings"
	"testing"
)

// Pure mapping. The external contract test covers the advisor-to-case round trip.
func TestPreflightWaitGuard(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		key   string
		value any
		want  string
	}{
		{"estimated_lock_ms", 100.0, "unknown"},
		{"lock_timeout_ms", 0, "warn"},
		{"lock_timeout_ms", 1, "pass"},
		{"lock_timeout_ms", 500, "pass"},
		{"lock_timeout_ms", 0.5, "unknown"},
		{"lock_timeout_ms", -1, "unknown"},
		{"lock_timeout_ms", float64(1 << 31), "unknown"},
		{"lock_timeout_ms", math.Inf(1), "unknown"},
		{"lock_timeout_ms", "500ms", "unknown"},
		{"lock_timeout_ms", nil, "unknown"},
	} {
		d := map[string]any{"estimated_lock_ms": 100.0}
		d[tc.key] = tc.value
		r := ddlPreflightFromFinding(measuredFinding(d))
		check := checkByName(r, "lock_timeout")
		if check.Status != tc.want || check.Detail == "" {
			t.Errorf("input %s=%v: %+v, want %s", tc.key, tc.value, check, tc.want)
		}
		if tc.want == "unknown" && !strings.Contains(strings.ToLower(check.Detail), "wait") {
			t.Errorf("missing wait limit needs a next step: %q", check.Detail)
		}
	}
}
