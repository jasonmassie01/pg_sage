package analyzer

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
)

// No shared state. At the recorded edge, cached allocations can still be in use.
func TestLimitDatesNextAllocation(t *testing.T) {
	for _, c := range []struct {
		last, edge, step int64
		full             bool
	}{
		{99, 100, 2, true}, {98, 100, 2, false},
		{-99, -100, -2, true}, {-98, -100, -2, false},
		{math.MaxInt64 - 2, math.MaxInt64, 3, true},
		{math.MinInt64 + 1, math.MinInt64, -2, true},
	} {
		s := collector.SequenceStats{LastValue: c.last, Limit: c.edge, IncrementBy: c.step,
			MinValue: min(int64(0), c.edge), MaxValue: max(int64(0), c.edge)}
		f, ok := counterFinding(s, time.Unix(1, 0))
		if !ok || (f.Detail["urgency"] == "now") != c.full ||
			c.full && !strings.Contains(f.Recommendation, "increment") {
			t.Errorf("last %d bound %d step %d, want full %v: %+v", c.last, c.edge, c.step, c.full, f)
		}
	}
}
