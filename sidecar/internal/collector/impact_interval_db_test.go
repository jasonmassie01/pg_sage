package collector

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/testdb"
)

// No concurrent resets here. The isolated database must see exactly the
// stated order of operations. Concurrent consumers are covered in optimizer.
func TestImpactIntervalSingleObjectReset(t *testing.T) {
	pool, c := resetEvidencePool(t)
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `INSERT INTO public.ev_t
		SELECT i, i FROM generate_series(1,1000) i;
		ANALYZE public.ev_t;
		SET enable_seqscan = off; SET enable_bitmapscan = off; SET enable_indexonlyscan = off;
		SELECT sum(id) FROM public.ev_t WHERE a = 42;
		RESET enable_seqscan; RESET enable_bitmapscan; RESET enable_indexonlyscan`); err != nil {
		t.Fatalf("ordinary index scan: %v", err)
	}
	if err := testdb.FlushIdleSessions(ctx, pool); err != nil {
		t.Fatal(err)
	}
	before := impactTable(t, c, func(ts TableStats) bool {
		return ts.NTupIns >= 1000 && ts.IdxTupFetch > 0
	})
	epoch := liveEpoch(t, pool)
	impactReset(t, pool, "public.ev_t", epoch)
	heap := impactTable(t, c, func(ts TableStats) bool { return ts.NTupIns == 0 })
	if heap.RelID != before.RelID || heap.IdxTupFetch != before.IdxTupFetch {
		t.Fatalf("heap reset changed index activity: before %+v after %+v", before, heap)
	}
	after := liveEpoch(t, pool)
	t.Logf("OID %d, heap reset, fetches %d -> %d, database epoch %s -> %s",
		heap.RelID, before.IdxTupFetch, heap.IdxTupFetch, epoch, after)
	impactReset(t, pool, "public.ev_a", after)
	idx := impactTable(t, c, func(ts TableStats) bool { return ts.IdxTupFetch == 0 })
	if idx.RelID != before.RelID {
		t.Fatalf("relation changed from %d to %d", before.RelID, idx.RelID)
	}
	t.Logf("index reset, fetches %d -> %d, database epoch %s -> %s",
		heap.IdxTupFetch, idx.IdxTupFetch, after, liveEpoch(t, pool))
	compareImpactResets(t, pool, c, heap, idx)
}

func impactReset(t *testing.T, pool *pgxpool.Pool, rel string, before time.Time) {
	t.Helper()
	if _, err := pool.Exec(t.Context(),
		"SELECT pg_stat_reset_single_table_counters($1::regclass)", rel); err != nil {
		t.Fatalf("reset %s: %v", rel, err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for !liveEpoch(t, pool).After(before) {
		if time.Now().After(deadline) {
			t.Fatalf("database epoch did not advance after resetting %s", rel)
		}
		time.Sleep(100 * time.Millisecond) // PostgreSQL 14 reports asynchronously.
	}
}

func impactTable(t *testing.T, c *Collector, ready func(TableStats) bool) TableStats {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	var last TableStats
	for {
		tables, err := c.collectTables(t.Context())
		if err != nil {
			t.Fatalf("read actual table keyset: %v", err)
		}
		for _, ts := range tables {
			if ts.SchemaName == "public" && ts.RelName == "ev_t" {
				last = ts
				if ready(ts) {
					return ts
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("table counters did not settle: %+v", last)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func compareImpactResets(t *testing.T, pool *pgxpool.Pool, c *Collector,
	heap, idx TableStats) {
	t.Helper()
	var wantHeap, wantIdx *time.Time
	if c.Capabilities().PGVersionNum >= 190000 {
		if err := pool.QueryRow(t.Context(), `SELECT t.stats_reset, i.stats_reset
			FROM pg_catalog.pg_stat_user_tables t JOIN pg_catalog.pg_stat_user_indexes i
			ON i.relid = t.relid WHERE t.relid = $1 AND i.indexrelname = 'ev_a'`,
			heap.RelID).Scan(&wantHeap, &wantIdx); err != nil {
			t.Fatal(err)
		}
		if wantHeap == nil || wantIdx == nil || !wantIdx.After(*wantHeap) {
			t.Fatalf("catalog epochs are not distinct: %v, %v", wantHeap, wantIdx)
		}
	}
	for step, ts := range []TableStats{heap, idx} {
		var got struct {
			Heap  *time.Time `json:"stats_reset"`
			Index *time.Time `json:"index_stats_reset"`
		}
		raw, err := json.Marshal(ts)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		expectedIdx := wantIdx
		if step == 0 {
			expectedIdx = nil
		}
		if !sameImpactReset(got.Heap, wantHeap) || !sameImpactReset(got.Index, expectedIdx) {
			t.Errorf("step %d got heap %v index %v, catalog %v and %v",
				step, got.Heap, got.Index, wantHeap, expectedIdx)
		}
	}
}

func sameImpactReset(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

// The test supplies the two actual wall-time readings around the table
// step. Neither uses the timestamp the collector assigns to the cycle.
func timedPublication(t *testing.T, c *Collector) (*Snapshot, time.Time, time.Time) {
	t.Helper()
	begin := time.Now()
	clock := begin
	c.now = func() time.Time { return clock }
	c.overrideStep("tables", func(ctx context.Context, s *Snapshot) error {
		var err error
		s.Tables, err = c.collectTables(ctx)
		clock = time.Now()
		return err
	})
	snap := collectAndPublish(t, c)
	return snap, begin, clock
}

// Exercise the publication path with actual wall time. A regrown counter
// after reset is not the delta, nor is it a permanent reason to stop.
func TestImpactIntervalPublishedCounters(t *testing.T) {
	pool, c := resetEvidencePool(t)
	var last time.Time
	check := func(first, count int, total, delta int64, valid bool) {
		t.Helper()
		tag, err := pool.Exec(t.Context(), `INSERT INTO public.ev_t
			SELECT g, g FROM generate_series($1::int,$2::int) g`, first, first+count-1)
		if err != nil || tag.RowsAffected() != int64(count) {
			t.Fatalf("insert %d rows: %v, %v", count, tag, err)
		}
		if err := testdb.FlushIdleSessions(t.Context(), pool); err != nil {
			t.Fatal(err)
		}
		snap, opened, closed := timedPublication(t, c)
		for _, ts := range snap.Tables {
			if ts.SchemaName != "public" || ts.RelName != "ev_t" {
				continue
			}
			activity, _, elapsed := ts.Activity(0)
			var want time.Duration
			if valid {
				want = opened.Sub(last)
			}
			if ts.NTupIns != total || activity.NTupIns != delta || elapsed != want {
				t.Fatalf("published total %d, delta %d, elapsed %s, want %d, %d, %s",
					ts.NTupIns, activity.NTupIns, elapsed, total, delta, want)
			}
			last = closed
			return
		}
		t.Fatalf("ev_t missing after collection, tables available %t", snap.Available("tables"))
	}
	check(1, 10, 10, 0, false)
	check(11, 5, 15, 5, true)
	impactReset(t, pool, "public.ev_t", liveEpoch(t, pool))
	check(16, 30, 30, 0, false)
	check(46, 7, 37, 7, true)
}
