package analyzer

import (
	"math"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
)

// Pure snapshot calculations. Real catalog selection has its own integration
// test. Missing and invalid observations must not pretend a counter ran out.
func TestLimitDatesSigned(t *testing.T) {
	for _, c := range []struct {
		name             string
		start, end, last int64
		pct              float64
	}{
		{"cross zero", -900, 100, 0, 90},
		{"negative only", -1001, -1, -11, 99},
		{"positive descending", 1001, 1, 11, 99},
		{"zero end", -100, 0, 0, 100},
		{"zero end descending", 100, 0, 5, 95},
		{"full span with one left", math.MinInt64, math.MaxInt64, math.MaxInt64 - 1, 100},
		{"full span used", math.MaxInt64, math.MinInt64, math.MinInt64, 100},
		{"low edge", math.MinInt64 + 100, math.MinInt64, math.MinInt64 + 1, 99},
		{"barely started", -900, 100, -899, 0},
		{"outside", 900, 800, 901, 0},
		{"empty", 0, 0, 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := collector.SequenceStats{SchemaName: "app", SequenceName: "offset_seq",
				MinValue: min(c.start, c.end), MaxValue: max(c.start, c.end), LastValue: c.last,
				Limit: c.end, IncrementBy: 1, DataType: "bigint"}
			if c.start > c.end {
				s.IncrementBy = -1
			}
			snap := &collector.Snapshot{Sequences: []collector.SequenceStats{s},
				CollectedAt: time.Unix(42, 0)}
			fs := ruleSequenceExhaustion(snap, nil, nil, nil)
			if c.pct == 0 {
				if len(fs) != 0 {
					t.Errorf("unexpected warning: %v", fs)
				}
				return
			}
			if len(fs) != 1 || fs[0].Detail["usage_pct"] != c.pct ||
				fs[0].Detail["effective_limit"] != c.end ||
				(fs[0].Detail["urgency"] == "now") != (c.last == c.end) ||
				fs[0].Detail["due_at"] != nil {
				t.Errorf("want %.2f%%, reached %v, no date without rate: %v", c.pct, c.last == c.end, fs)
			}
		})
	}
}
