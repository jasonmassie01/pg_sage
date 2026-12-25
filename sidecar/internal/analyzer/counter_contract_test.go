package analyzer

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
)

// Pure data, no shared mutation. Reachability is exercised on PostgreSQL in catalogfacts.
func TestCounterBoundedByReferencingColumn(t *testing.T) {
	current := collector.SequenceStats{SchemaName: "app", SequenceName: "orders_seq",
		LastValue: 1900000000, MaxValue: 1 << 62, MinValue: 1, IncrementBy: 1,
		Bound: "app.item.order_id", BoundType: "integer", Limit: 2147483647}
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s := &collector.Snapshot{Sequences: []collector.SequenceStats{current}, CollectedAt: at}
	got := ruleSequenceExhaustion(s, nil, nil, nil)
	if len(got) != 1 || got[0].Severity != "warning" ||
		got[0].Detail["limit_column"] != current.Bound {
		t.Fatalf("child %v", got)
	}
	s.Sequences[0].Cycle = true
	if len(ruleSequenceExhaustion(s, nil, nil, nil)) > 0 {
		t.Error("unconstrained cycle")
	}
	s.Sequences[0].Keyed = true
	if len(ruleSequenceExhaustion(s, nil, nil, nil)) != 1 {
		t.Error("unique key collision missed")
	}
	s.Sequences[0].IncrementBy = -1
	s.Sequences[0].LastValue = -1900000000
	s.Sequences[0].Limit = -2147483648
	s.Sequences[0].MaxValue = -1
	s.Sequences[0].MinValue = -1 << 62
	if got = ruleSequenceExhaustion(s, nil, nil, nil); len(got) != 1 ||
		got[0].Severity != "warning" {
		t.Errorf("descending mirror %v", got)
	}
}

func TestCounterAtLimitIsUrgentWithoutTrend(t *testing.T) {
	c := collector.SequenceStats{SchemaName: "app", SequenceName: "orders_seq",
		DataType: "integer", LastValue: 1000, MaxValue: 1000, MinValue: 1,
		IncrementBy: 1, Limit: 1000}
	got, ok := counterFinding(c, time.Unix(1, 0))
	if !ok || got.Severity != "critical" || got.Detail["urgency"] != "now" ||
		got.Detail["usage_pct"] != 100.0 {
		t.Fatalf("at limit: %+v", got)
	}
}
