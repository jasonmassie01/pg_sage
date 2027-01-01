package executor

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestObjectEpochExecutor(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 22, 13, 0, 0, 0, time.UTC)
	window := 7 * 24 * time.Hour
	old := now.Add(-2 * window)
	for _, tc := range []struct {
		epoch  time.Time
		reason string
	}{
		{time.Time{}, "unknown"},
		{now.Add(-window + time.Microsecond), "reset"},
		{now.Add(time.Minute), "reset"},
		{now.Add(-window), ""},
	} {
		e := unusedEvidence{matches: 1, scans: 5, lastScan: &old, epoch: tc.epoch}
		got := e.broken(now, window)
		if (got == "") != (tc.reason == "") || !strings.Contains(got, tc.reason) {
			t.Errorf("epoch %v: reason %q, want %q", tc.epoch, got, tc.reason)
		}
	}
}

func TestObjectEpochLastRead(t *testing.T) {
	pool := evidencePool(t)
	ctx := context.Background()
	const reset = `SELECT pg_stat_reset_single_table_counters('public.ev_a'::regclass)`
	if _, err := pool.Exec(ctx, reset); err != nil {
		t.Fatal(err)
	}
	after, err := readUnusedEvidence(ctx, pool, "public.ev_a")
	if err != nil || after.matches != 1 || after.scans != 0 ||
		!strings.Contains(after.broken(time.Now(), defaultUnusedWindow), "reset") {
		t.Fatalf("no live hold after reset: %+v, %v", after, err)
	}
	old, cancel := context.WithCancel(ctx)
	cancel()
	if got, err := readUnusedEvidence(old, pool, "public.ev_a"); !errors.Is(err, context.Canceled) ||
		got.matches != 0 || got.broken(time.Now(), defaultUnusedWindow) == "" {
		t.Fatalf("lost cancellation: %+v, %v", got, err)
	}
}
