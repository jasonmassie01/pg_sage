package rca

import (
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
)

// Pure message construction. No persistence, recovery clock or I/O errors here.
func TestOnCallSlotInvalidation(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"", "warehouse"} {
		s := &Signal{ID: "log_replication_slot_inactive", FiredAt: time.Now(),
			Metrics: map[string]any{"slot_name": name}}
		inc := logTreeReplicationSlot(s)
		if !strings.HasPrefix(inc.RootCause, "PostgreSQL invalidated ") ||
			!strings.Contains(inc.RootCause, name) || strings.Contains(inc.RootCause, "WAL") ||
			len(inc.CausalChain) != 1 || inc.CausalChain[0].Evidence != inc.RootCause {
			t.Fatalf("invalidation without measured retention: %q", inc.RootCause)
		}
	}
}

func TestOnCallFullCapacity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		used, usable int
		full         bool
	}{{69, 70, false}, {70, 70, true}, {71, 70, true}, {0, 0, false}, {11, -1, false}} {
		curr := quietSnapshot()
		curr.System.Pressure = &collector.SessionPressure{Used: tc.used, Usable: tc.usable}
		s := &Signal{ID: "connections_high", Severity: "critical", FiredAt: curr.CollectedAt}
		inc := newTestEngine().treeConnectionsHigh(s, nil, curr, nil, nil)
		const title = "No usable connection slots remain."
		if (inc.RootCause == title) != tc.full || inc.RootCause == "" ||
			len(inc.CausalChain) != 1 || inc.Severity != s.Severity ||
			inc.CausalChain[0].Evidence != connectionEvidence(curr.System.Pressure) {
			t.Errorf("capacity %d/%d: %q", tc.used, tc.usable, inc.RootCause)
		}
	}
}
