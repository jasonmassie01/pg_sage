package collector

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Trace completed reads in a real multi-page collection, on first use
// and after catalog caches have warmed. A second standalone epoch read
// costs a round trip on every collector cycle. The system read closes it.
func TestImpactIntervalEpochRoundTrips(t *testing.T) {
	pool, c := resetEvidencePool(t)
	if _, err := pool.Exec(t.Context(),
		"CREATE TABLE public.epoch_tail (id int PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	c.cfg.Collector.BatchSize = 1
	var trace strings.Builder
	c.onCatalogQuery = func(_ context.Context, _ pgx.Tx, sql string, _ []any) {
		switch sql {
		case relationStatsEpochSQL:
			trace.WriteByte('E')
		case tableStatsSQL, tableStatsSQL19:
			trace.WriteByte('T')
		case indexStatsSQL:
			trace.WriteByte('I')
		case systemStatsSQL14, systemStatsSQL17, systemStatsSQL18:
			trace.WriteByte('S')
		}
	}
	for cycle := range 2 {
		trace.Reset()
		s := collectAndPublish(t, c)
		db := liveEpoch(t, pool)
		if !s.relationEpochBefore.Equal(db) || !s.System.RelationStatsEpoch.Equal(db) ||
			len(s.Tables) < 2 || len(s.Indexes) < 3 {
			t.Fatalf("cycle %d: opening %v closing %v database %v, %d tables, %d indexes",
				cycle, s.relationEpochBefore, s.System.RelationStatsEpoch,
				db, len(s.Tables), len(s.Indexes))
		}
		// An empty final page proves a full keyset pass when batch size is one.
		want := "E" + strings.Repeat("T", len(s.Tables)+1) +
			strings.Repeat("I", len(s.Indexes)+1) + "S"
		if got := trace.String(); got != want {
			t.Errorf("cycle %d: epoch/table/index/system reads %s, want %s", cycle, got, want)
		}
	}
}

// A timeout at the system step must surface to the caller. It cannot
// publish the opening epoch as a successful closing observation.
func TestImpactIntervalEpochTimeout(t *testing.T) {
	pool, c := resetEvidencePool(t)
	before := collectAndPublish(t, c)
	expired, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	if got := c.collectRelationStatsEpoch(expired); !got.IsZero() {
		t.Fatalf("expired opening returned %v", got)
	}
	var closed SystemStats
	c.overrideStep("system", func(context.Context, *Snapshot) error {
		var err error
		closed, err = c.collectSystem(expired)
		return err
	})
	s, err := c.collect(t.Context())
	if s != nil || !errors.Is(err, context.DeadlineExceeded) ||
		!closed.RelationStatsEpoch.IsZero() || c.LatestSnapshot() != before {
		t.Fatalf("timed-out system read: snapshot %t, epoch %v, error %v",
			s != nil, closed.RelationStatsEpoch, err)
	}
	delete(c.stepOverrides, "system")
	after := collectAndPublish(t, c)
	expected := liveEpoch(t, pool)
	if after == before || !after.System.RelationStatsEpoch.Equal(expected) ||
		!after.relationEpochBefore.Equal(expected) {
		t.Fatalf("recovery: opening %v closing %v, want %v",
			after.relationEpochBefore, after.System.RelationStatsEpoch, expected)
	}
}
