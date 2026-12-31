package advisor

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/collector"
)

// Snapshots are consumed sequentially. No concurrent mutation or database
// operations here. Real heap reads are covered by the custodian tests.
func TestBloatCountsWindowReset(t *testing.T) {
	then := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
	reset := then.Add(time.Hour)
	row := collector.TableStats{SchemaName: "app", RelName: "mail", NLiveTup: 900, NDeadTup: 100}
	key := tableKey{"app", "mail"}
	start := tablesStart{at: then, tables: map[tableKey]deadCount{key: {live: 0, dead: 2000}}}
	if got := bloatTrend(row, start, true); got != "unknown" {
		t.Errorf("prior zero live count reported %q", got)
	}
	start.tables[key] = deadCount{live: 3000, dead: 2000}
	row.StatsReset = &reset
	if got := bloatTrend(row, start, true); got != "unknown" {
		t.Errorf("spanning reset reported %q", got)
	}
	reset = then.Add(-time.Hour)
	if got := bloatTrend(row, start, true); got != "shrinking" {
		t.Errorf("valid history reported %q", got)
	}
}

func TestBloatCountsBreakStreakWhenAbsent(t *testing.T) {
	open := []analyzer.Finding{{Category: "bloat_remediation", ObjectIdentifier: "public.t1"}}
	absent := bloatSnap(10)
	absent.Tables[0].RelName = "other"
	for _, gap := range []*collector.Snapshot{absent, {}} {
		a := lifecycleAdvisor(walOnlyConfig(""), nil, &fakeOpen{})
		for i, snap := range []*collector.Snapshot{bloatSnap(1), gap, bloatSnap(2), bloatSnap(3)} {
			want := 1
			if i == 3 {
				want = 0
			}
			if got := a.resolveOpen(snap, open); len(got.kept) != want {
				t.Errorf("gap tables %d, step %d kept %d, want %d", len(gap.Tables), i, len(got.kept), want)
			}
		}
	}
}
