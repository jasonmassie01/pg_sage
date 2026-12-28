package analyzer

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/collector"
)

// Each clock is owned by one analyzer goroutine. Independent clocks can
// be evaluated simultaneously. Persist the later reset before the next read.
func TestObjectEpochClockNeverRewinds(t *testing.T) {
	for name, age := range map[string]time.Duration{"inside": day, "future": -time.Hour} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			now := resetT
			e := resetExtras(now.Add(-30*day), &now)
			s := resetSnap(0, 20, now.Add(-30*day))
			reset := now.Add(-age)
			s.Indexes[0].StatsReset = &reset
			if got := ruleUnusedIndexes(s, nil, unusedCfg(), e); len(got) != 0 {
				t.Fatalf("reset generated a finding: %+v", got)
			}
			if !e.FirstSeen["public.idx_x"].Equal(reset) {
				t.Errorf("recorded %v instead of latest evidence %v", e.FirstSeen, reset)
			}
			s.Indexes[0].StatsReset = nil
			now = now.Add(time.Minute)
			if got := ruleUnusedIndexes(s, nil, unusedCfg(), e); len(got) != 0 {
				t.Fatal("missing object stamp revived pre-reset disuse")
			}
			now = reset.Add(7 * day)
			if got := ruleUnusedIndexes(s, nil, unusedCfg(), e); len(got) != 1 ||
				got[0].Detail["unused_since"] != reset.UTC().Format(time.RFC3339) {
				t.Fatalf("clean window boundary: %+v", got)
			}
		})
	}
}

func TestObjectEpochHoldBoundary(t *testing.T) {
	now := resetT
	ident := "public.idx_x"
	seen := now.Add(-3 * day)
	e := resetExtras(seen, &now)
	e.IndexOID = map[string]uint32{ident: 20}
	for _, delta := range []time.Duration{-time.Microsecond, 0, time.Microsecond} {
		reset := seen.Add(delta)
		idx := collector.IndexStats{IndexRelID: 20, StatsReset: &reset}
		held := heldUnused([]string{ident}, map[string]collector.IndexStats{ident: idx},
			e, now.Add(-30*day), 7*day, now)
		if len(held) == 1 && !held[ident].since.Equal(seen) ||
			(len(held) == 1) != (delta <= 0) {
			t.Errorf("reset %v relative to first sighting: %+v", delta, held)
		}
	}
}

// Exercise restart with a previously open warning after the owner extends
// the observation window. Only the index whose counter reset may lose its hold.
func TestObjectEpochDatabaseRestart(t *testing.T) {
	base, pool, _ := clockDB(t, "epoch_restart")
	now := resetT.Add(-3 * day)
	old := clockAnalyzer(pool, &now)
	old.cfg.Analyzer.UnusedIndexWindowDays = 2
	s := clockIndexes(map[string]uint32{"a": 100, "b": 101}, 0)
	s.System.RelationStatsEpoch = resetT.Add(-30 * day)
	dbClockCycle(t, old, s)
	now = resetT.Add(-2 * time.Hour)
	if got := dbClockCycle(t, old, s); len(got) != 2 {
		t.Fatalf("missing initial warnings: %v", got)
	}
	now = resetT
	reset := now.Add(-time.Hour)
	s.Indexes[0].StatsReset = &reset
	fresh := clockAnalyzer(pool, &now)
	fresh.cfg.Analyzer.UnusedIndexWindowDays = 7
	if got := dbClockCycle(t, fresh, s); len(got) != 0 {
		t.Fatalf("unexpected new warnings: %v", got)
	}
	assertEpochStatus(t, base, "public.a", "resolved")
	assertEpochStatus(t, base, "public.b", "open")
	table := readClockTable(t, base)
	if !table["public.a"].since.Equal(reset) ||
		!table["public.b"].since.Equal(resetT.Add(-3*day)) {
		t.Fatalf("independent clocks not persisted: %+v", table)
	}
	now = reset.Add(7*day - time.Microsecond)
	s.Indexes[0].StatsReset = nil
	resumed := clockAnalyzer(pool, &now)
	resumed.cfg.Analyzer.UnusedIndexWindowDays = 7
	if got := dbClockCycle(t, resumed, s); len(got) != 1 || got[0].ObjectIdentifier != "public.b" {
		t.Fatalf("old warning revived before the exact boundary: %+v", got)
	}
}

func assertEpochStatus(t *testing.T, db *pgxpool.Pool, ident, status string) {
	t.Helper()
	var count int
	err := db.QueryRow(context.Background(), `SELECT count(*) FROM sage.findings
	    WHERE object_identifier=$1 AND category='unused_index' AND status=$2`,
		ident, status).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("%s %s rows=%d: %v", ident, status, count, err)
	}
}
