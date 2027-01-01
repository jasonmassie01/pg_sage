package collector

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// These tests insert a controlled change between the actual catalog reads.
// The order is essential. Concurrent readers are covered by the rollover tests.
func impactPublishedTable(t *testing.T, c *Collector) TableStats {
	t.Helper()
	s := collectAndPublish(t, c)
	for _, name := range []string{"tables", "indexes", "system"} {
		if !s.Available(name) {
			t.Fatalf("needed %s: %s", name, s.Unavailable[name])
		}
	}
	for _, ts := range s.Tables {
		if ts.SchemaName == "public" && ts.RelName == "ev_t" {
			return ts
		}
	}
	t.Fatal("missing public.ev_t after collection")
	return TableStats{}
}

func impactInsert(t *testing.T, pool *pgxpool.Pool, first, count int) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `INSERT INTO public.ev_t
		SELECT g, g FROM generate_series($1::int,$2::int) g`, first, first+count-1)
	if err != nil || tag.RowsAffected() != int64(count) {
		t.Fatalf("insert %d rows: %v, %v", count, tag, err)
	}
	if err := testdb.FlushIdleSessions(t.Context(), pool); err != nil {
		t.Fatalf("publish insert counters: %v", err)
	}
}

// The cycle labels are one hour apart. The pages containing the table
// are read just 3,570 seconds apart. Bound the exposure independently.
func TestImpactIntervalPageExposure(t *testing.T) {
	pool, c := resetEvidencePool(t)
	nominal := time.Now().UTC().Add(time.Minute)
	clock, delay := nominal, 31*time.Second
	c.now = func() time.Time { return clock }
	c.overrideStep("tables", func(ctx context.Context, s *Snapshot) error {
		s.CollectedAt = nominal
		clock = nominal.Add(delay)
		var err error
		s.Tables, err = c.collectTables(ctx)
		return err
	})
	start := impactPublishedTable(t, c)
	if start.NTupIns != 0 {
		t.Fatalf("expected an empty table, got %d inserts", start.NTupIns)
	}
	impactInsert(t, pool, 1, 50000)
	nominal = nominal.Add(time.Hour)
	clock, delay = nominal, time.Second
	closing := impactPublishedTable(t, c)
	delta, _, elapsed := closing.Activity(0)
	if delta.NTupIns != 50000 || elapsed <= 0 || elapsed > 3570*time.Second {
		t.Fatalf("expected 50,000 writes over at most 3,570s, got %d in %s",
			delta.NTupIns, elapsed)
	}
}

// The second reader really sees these entries. They belong to the next
// table period since all of them arrived after the closing table read.
func TestImpactIntervalEntriesAfterPage(t *testing.T) {
	pool, c := resetEvidencePool(t)
	impactInsert(t, pool, 1, 1000)
	impactPublishedTable(t, c)
	inject := true
	c.overrideStep("indexes", func(ctx context.Context, s *Snapshot) error {
		if inject {
			inject = false
			if _, err := pool.Exec(ctx, `SET enable_seqscan = off;
				SET enable_bitmapscan = off;
				SELECT sum(id) FROM public.ev_t WHERE a BETWEEN 1 AND 1000;
				RESET enable_bitmapscan; RESET enable_seqscan`); err != nil {
				return err
			}
			if err := testdb.FlushIdleSessions(ctx, pool); err != nil {
				return err
			}
		}
		var err error
		s.Indexes, err = c.collectIndexes(ctx)
		return err
	})
	ts := impactPublishedTable(t, c)
	var arrived int64
	for _, index := range c.LatestSnapshot().Indexes {
		if index.SchemaName == "public" && index.RelName == "ev_t" {
			arrived += index.IdxTupRead
		}
	}
	if arrived < 1000 {
		t.Fatalf("control scan read %d entries, expected at least 1,000", arrived)
	}
	_, entries, elapsed := ts.Activity(0)
	if elapsed <= 0 || entries != 0 {
		t.Errorf("late entries credited early: %.0f in %s", entries, elapsed)
	}
	_, entries, elapsed = impactPublishedTable(t, c).Activity(0)
	if elapsed <= 0 || entries != float64(arrived) {
		t.Errorf("next table period missed entries: %.0f, want %d", entries, arrived)
	}
}

// A server timestamp behind the observer cannot disprove an in-flight
// reset. PG14-18 provide no per-object reset timestamps to rescue the read.
func TestImpactIntervalEpochCrossesScan(t *testing.T) {
	pool, c := resetEvidencePool(t)
	impactInsert(t, pool, 1, 100)
	clock := time.Now().UTC().Add(time.Minute)
	c.now = func() time.Time { return clock }
	reset := true
	c.overrideStep("indexes", func(ctx context.Context, s *Snapshot) error {
		s.CollectedAt = clock
		if reset {
			reset = false
			impactReset(t, pool, "public.ev_t", liveEpoch(t, pool))
		}
		var err error
		s.Indexes, err = c.collectIndexes(ctx)
		return err
	})
	mixed := impactPublishedTable(t, c)
	if mixed.NTupIns != 100 || !liveEpoch(t, pool).Before(clock) {
		t.Fatalf("need the old count and an earlier server clock: %+v", mixed)
	}
	impactInsert(t, pool, 101, 110)
	clock = clock.Add(time.Hour)
	fresh := impactPublishedTable(t, c)
	delta, _, elapsed := fresh.Activity(0)
	if fresh.NTupIns != 110 || elapsed != 0 || delta.NTupIns != 0 {
		t.Errorf("mixed sample seeded a price: total %d delta %d elapsed %v",
			fresh.NTupIns, delta.NTupIns, elapsed)
	}
	impactInsert(t, pool, 211, 5)
	clock = clock.Add(time.Hour)
	delta, _, elapsed = impactPublishedTable(t, c).Activity(0)
	if delta.NTupIns != 5 || elapsed != time.Hour {
		t.Errorf("fresh readings did not recover: delta %d over %v", delta.NTupIns, elapsed)
	}
}

// Building an index leaves heap scan counters that can independently
// reveal a reset. A newly created plain heap has no such secondary clue.
func TestImpactIntervalPlainHeapCrossesScan(t *testing.T) {
	pool, c := resetEvidencePool(t)
	if _, err := pool.Exec(t.Context(), `CREATE TABLE public.plain_window (id int);
		INSERT INTO public.plain_window SELECT g FROM generate_series(1,100) g`); err != nil {
		t.Fatal(err)
	}
	clock := time.Now().UTC().Add(time.Minute)
	c.now = func() time.Time { return clock }
	reset := true
	c.overrideStep("indexes", func(ctx context.Context, s *Snapshot) error {
		s.CollectedAt = clock
		if reset {
			reset = false
			impactReset(t, pool, "public.plain_window", liveEpoch(t, pool))
		}
		var err error
		s.Indexes, err = c.collectIndexes(ctx)
		return err
	})
	read := func() TableStats {
		if err := testdb.FlushIdleSessions(t.Context(), pool); err != nil {
			t.Fatal(err)
		}
		for _, ts := range collectAndPublish(t, c).Tables {
			if ts.SchemaName == "public" && ts.RelName == "plain_window" {
				return ts
			}
		}
		t.Fatal("plain_window not collected")
		return TableStats{}
	}
	first := read()
	if first.SeqScan != 0 || first.NTupIns != 100 || !liveEpoch(t, pool).Before(clock) {
		t.Fatalf("need 100 inserts and no scans before reset: %+v", first)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO public.plain_window
		SELECT g FROM generate_series(1,110) g`); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(time.Hour)
	second := read()
	delta, _, elapsed := second.Activity(0)
	if second.NTupIns != 110 || delta.NTupIns != 0 || elapsed != 0 {
		t.Fatalf("mixed snapshot seeded price: total %d delta %d in %v",
			second.NTupIns, delta.NTupIns, elapsed)
	}
}
