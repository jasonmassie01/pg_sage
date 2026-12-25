package forecaster

import (
	"context"
	"testing"
	"time"
)

// One microsecond separates the reset sample from an older, larger pair.
// A later incomplete split must not replace either counter. The caller's
// coverage and backend peaks still include that row. The existing connection
// limit tests exercise concurrent calls with the same forecaster.
func TestDailySystemResetPreservesPairedCountersAndCoverage(t *testing.T) {
	pool, ctx := phase2RequireDB(t)
	cleanupSnapshots(t, pool, ctx, "system")
	t.Cleanup(func() { cleanupSnapshots(t, pool, context.Background(), "system") })
	start := dayStart(1).Add(8 * time.Hour)
	reset := start.Add(time.Microsecond)
	end := start.Add(2 * time.Second)
	initial := ckptRow(900, 120)
	initial["db_size_bytes"] = 100
	initial["interval"] = map[string]any{"blks_accessed": 10, "cache_hit_ratio": 0.8}
	last := ckptRow(2, 1)
	last["db_size_bytes"] = 300
	last["interval"] = map[string]any{"blks_accessed": 30, "cache_hit_ratio": 0.4}
	insertSnapshot(t, ctx, pool, reset, "system", last)
	insertSnapshot(t, ctx, pool, start, "system", initial)
	insertSnapshot(t, ctx, pool, end, "system", map[string]any{
		"checkpoints_timed": "orphan", "db_size_bytes": 0, "client_backends": 29,
		"reserved_connections": 3, "max_connections": 205})
	got, err := QueryDailySystemAggs(ctx, pool, 2)
	if err != nil || len(got) != 1 {
		t.Fatalf("read reset day: %v, %v", got, err)
	}
	a := got[0]
	if a.CheckpointsUnknown || a.CheckpointsTimed != 2 || a.CheckpointsRequested != 1 ||
		!a.CheckpointsLastAt.Equal(reset) || a.CacheUnknown || a.CacheBlocksAccessed != 40 ||
		a.CacheHitRatio != 0.5 || a.MaxDBSizeBytes != 300 || a.AvgDBSizeBytes != 200 ||
		!a.HasClientCounts || a.MaxClientBackends != 29 || a.MaxReservedConnections != 3 ||
		a.MaxConnections != 205 || a.Samples != 3 || !a.FirstAt.Equal(start) || !a.LastAt.Equal(end) {
		t.Fatalf("reset or coverage lost: %+v", a)
	}
	insertSnapshot(t, ctx, pool, end.Add(time.Second), "system", map[string]any{
		"checkpoints_timed": "invalid", "checkpoints_requested": 2})
	if rows, err := QueryDailySystemAggs(ctx, pool, 2); err == nil || rows != nil {
		t.Fatalf("invalid complete split returned %+v, error %v", rows, err)
	}
}
