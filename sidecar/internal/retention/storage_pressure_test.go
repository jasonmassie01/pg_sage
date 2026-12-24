package retention

import (
	"slices"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/partition"
)

func TestStoragePressureAllowsOnlyExpendableHistory(t *testing.T) {
	c := New(nil, config.DefaultConfig(), noopLog)
	var names []string
	for _, r := range c.pressureRules() {
		names = append(names, r.table)
		switch r.table {
		case "query_store":
			if r.days != 7 {
				t.Fatal(r)
			}
		case "explain_cache":
			if r.days != 30 {
				t.Fatal(r)
			}
		case "snapshots":
			if (r.days != 7 && r.days != 2) || r.extra == "" {
				t.Fatal(r)
			}
		case "query_rollup_hourly":
			if r.days != 14 || r.extra == "" {
				t.Fatal(r)
			}
		default:
			t.Fatalf("non-history data at risk %+v", r)
		}
	}
	if !slices.Equal(names, []string{"query_store", "explain_cache", "snapshots",
		"query_rollup_hourly", "snapshots"}) {
		t.Fatalf("order %v", names)
	}
	off := New(nil, &config.Config{}, noopLog)
	if got := off.pressureRules(); len(got) != 0 {
		t.Fatalf("disabled history %+v", got)
	}
}

func TestStoragePressureStopsAtMarginAndPreservesRecentDays(t *testing.T) {
	pool, ctx := requireDB(t)
	tbl := partition.Snapshots
	start := rebound(t, ctx, tbl, 9)
	t.Cleanup(func() { rebound(t, ctx, tbl, 3) })
	c := New(pool, config.DefaultConfig(), noopLog)
	stats := newRunStats()
	label := tbl.DayName(start)
	old := start.Add(time.Hour)
	insertBlob(t, ctx, old, 1)
	excess := int64(1)
	err := c.trimPressureDays(ctx, tbl, 7, &stats, &excess)
	if err != nil || len(stats.Dropped) != 1 || stats.Dropped[0] != label || excess > 0 {
		t.Fatalf("cutoff err=%v dropped=%v excess=%d", err, stats.Dropped, excess)
	}
	excess = 1 << 50
	if err := c.trimPressureDays(ctx, tbl, 2, &stats, &excess); err != nil {
		t.Fatal(err)
	}
	for _, date := range []time.Time{time.Now(), time.Now().Add(-24 * time.Hour), time.Now().Add(-48 * time.Hour)} {
		if !slices.Contains(partitionNames(t, ctx, tbl), tbl.DayName(date)) {
			t.Fatalf("lost %v, dropped %v", date, stats.Dropped)
		}
	}
	assertNoOrphans(t)
}
