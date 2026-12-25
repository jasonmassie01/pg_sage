package card_test

import (
	"math"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/card"
)

// These projections take caller-owned values only. Parallel subtests also exercise
// the concurrent catalogue cache. Actual database reads are covered under api.
func TestObservedCounterAndRegressionCopy(t *testing.T) {
	for _, tc := range []struct {
		kind         string
		detail       map[string]any
		want, reject string
	}{
		{"sequence_exhaustion", map[string]any{"usage_pct": 99.98}, "99%", "100%"},
		{"sequence_exhaustion", map[string]any{"usage_pct": 101.0}, "ID counter", "%"},
		{"sequence_exhaustion", nil, "ID counter", "new rows in public.tickets_id_seq"},
		{"query_regression", map[string]any{"interval_mean_ms": 800.0,
			"baseline_ms": 100.0, "query": "SELECT private"}, "8 times slower", "private"},
		{"query_regression", map[string]any{"interval_mean_ms": 90.0,
			"baseline_ms": 80.0}, "12% slower", "last week"},
		{"query_regression", map[string]any{"interval_mean_ms": math.Inf(1),
			"baseline_ms": 1.0}, "Check this", "slower"},
		{"query_regression", map[string]any{"interval_mean_ms": 800.0,
			"baseline_ms": 0.0}, "Check this", "slower"},
		{"recoverability_unknown", nil, "There may be one", "no backups"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			t.Parallel()
			item := card.FromFact(card.Fact{ID: "id", DatabaseName: "shop", Title: "Check this",
				Category: tc.kind, Object: "public.tickets_id_seq", Detail: tc.detail})
			label := item.Title + " " + item.Effect + " " + item.Sure
			if err := card.Validate(item); err != nil || !strings.Contains(label, tc.want) ||
				strings.Contains(label, tc.reject) {
				t.Fatalf("%v: %+v", err, item)
			}
		})
	}
}
