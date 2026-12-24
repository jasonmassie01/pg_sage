package analyzer

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/collector"
)

// Read-only rule. The collector integration test supplies its tagged SQL counts.
func TestCapacityAdviceExcludesSelfWithoutMutatingSnapshot(t *testing.T) {
	u := &collector.StatStatementsUsage{Entries: 1000, Own: 201, Classified: true}
	s := pgssUsageSnap(1000, u)
	if got := ruleStatStatementsCapacity(s, nil, nil, nil); len(got) != 0 {
		t.Fatalf("own load: %+v", got)
	}
	u.Own = 200
	got := ruleStatStatementsCapacity(s, nil, nil, nil)
	if len(got) != 1 || got[0].Detail["tracked_queries"] != 800 || u.Entries != 1000 {
		t.Fatalf("at threshold %+v snapshot=%+v", got, u)
	}
}
