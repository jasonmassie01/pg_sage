package advisor

import (
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/collector"
)

// No concurrent access here. One advisor processes snapshots in order.
// The existing live bloat and history failure tests cover data collection.
func TestBloatCountsResetAndFloor(t *testing.T) {
	row := collector.TableStats{RelName: "mail", RelTuples: 10_000_000,
		NDeadTup: 2000, TableBytes: 100 << 30}
	other := collector.TableStats{RelName: "queue", NLiveTup: 900, NDeadTup: 100, TableBytes: 1 << 30}
	top, omitted := rankBloatCandidates([]collector.TableStats{row, other}, openGate{}, 1)
	if len(top) != 1 || omitted != 0 || top[0].RelName != "queue" {
		t.Errorf("reset table displaced a qualifying table: %v, omitted %d", relNames(top), omitted)
	}
	row.RelTuples = 20_000
	if !qualifiesForBloat(row) || deadBytes(row) != float64(10<<30) {
		t.Errorf("10 percent boundary, rank weight %v", deadBytes(row))
	}
	row.NDeadTup--
	if qualifiesForBloat(row) {
		t.Error("below 10 percent of catalog rows")
	}
	row.NLiveTup = -1
	row.NDeadTup = 20_000
	if qualifiesForBloat(row) {
		t.Error("invalid live estimate")
	}
}

func TestBloatCountsKeepFindingAcrossReset(t *testing.T) {
	a := lifecycleAdvisor(walOnlyConfig(""), nil, &fakeOpen{})
	open := []analyzer.Finding{{Category: "bloat_remediation", ObjectIdentifier: "public.t1"}}
	for i, dead := range []int64{10, 2000, 0, 0, 10, 10} {
		snap := bloatSnap(dead)
		if i >= 1 && i <= 3 {
			snap.Tables[0].NLiveTup = 0
			snap.Tables[0].RelTuples = 10_000_000
		}
		want := 1
		if i == 5 {
			want = 0
		}
		if got := a.resolveOpen(snap, open); len(got.kept) != want {
			t.Errorf("sample %d retained %d, want %d", i, len(got.kept), want)
		}
	}
}

func TestBloatCountsTrendNeedsComparableCounts(t *testing.T) {
	start := tablesStart{tables: map[tableKey]deadCount{{"app", "queue"}: {live: 8000, dead: 2000}}}
	row := collector.TableStats{SchemaName: "app", RelName: "queue", NLiveTup: 36_000, NDeadTup: 4000}
	trend := bloatTrend(row, start, true)
	if !strings.Contains(trend, "count rose") || !strings.Contains(trend, "share fell") {
		t.Errorf("backlog doubled, trend = %q", trend)
	}
	row.NLiveTup = 0
	row.RelTuples = 20_000
	trend = bloatTrend(row, start, true)
	if trend != "unknown" {
		t.Errorf("mixed denominators: %q", trend)
	}
	text := bloatTableContext(row, trend, start, true)
	if !strings.Contains(text, "20.0%") || !strings.Contains(text, "catalog") ||
		strings.Contains(text, "share of data size") || strings.Contains(bloatSystemPrompt, "bloat_pct") {
		t.Errorf("dead counts cannot measure bytes or prove a rewrite: %s", text)
	}
}
