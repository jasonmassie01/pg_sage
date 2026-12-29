package collector

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/histstore"
	"github.com/pg-sage/sidecar/internal/partition"
	"github.com/pg-sage/sidecar/internal/testsupport/histfixture"
)

const publicationQueryID = 691305

func publicationQuery(calls int64) []QueryStats {
	return []QueryStats{{QueryID: publicationQueryID, Calls: calls,
		Query: "SELECT id FROM public.p WHERE id=$1", Rows: calls,
		MeanExecTime: 2, TotalExecTime: 2 * float64(calls)}}
}

func historyPlacement(p *histfixture.Pair, mode histstore.Mode) *pgxpool.Pool {
	if mode == histstore.ModeMeta {
		return p.Meta
	}
	return p.Monitored
}

// PostgreSQL stores whole microseconds. The two readings straddle a UTC
// partition boundary and have distinct sub-microsecond remainders.
func TestImpactIntervalCaptureClock(t *testing.T) {
	p, fresh := boundarySetup(t)
	// The initial history partition spans today and tomorrow. Exercise
	// two real daily partitions beyond that cutover and bootstrap's horizon.
	midnight := partition.DayStart(time.Now()).AddDate(0, 0, 8)
	for _, mode := range histfixture.Modes() {
		p.Switch(t, mode)
		c, store := fresh(), histstore.Resolve(p.Monitored)
		for i, at := range []time.Time{midnight.Add(-7), midnight.Add(571)} {
			calls := int64(i + 1)
			s := &Snapshot{CollectedAt: at, Queries: publicationQuery(calls),
				System: SystemStats{RelationStatsEpoch: at.Add(-time.Hour)}}
			s.ObserveRelations(nil)
			boundaryPersist(t, c, s)
			c.recordQueryStore(t.Context(), s)
			var recorded, collected, stamped time.Time
			var child string
			err := store.QueryRow(t.Context(), `SELECT q.captured_at, q.tableoid::regclass::text,
					s.collected_at, (s.data->'relation_continuity'->>'at')::timestamptz
				FROM sage.query_store q CROSS JOIN sage.snapshots s
				WHERE {db:q} AND {db:s} AND q.queryid=$1 AND q.calls=$2
				AND s.collected_at=$3 AND s.category='system'`, publicationQueryID, calls, at).
				Scan(&recorded, &child, &collected, &stamped)
			if err != nil || !recorded.Equal(collected) || !stamped.Equal(collected) ||
				recorded.UnixMicro() != at.UnixMicro() || child != "sage."+partition.QueryStore.DayName(at) {
				t.Errorf("%s capture at %v: query %v, catalog %v, marker %v, table %s, error %v",
					mode, at, recorded, collected, stamped, child, err)
			}
		}
	}
}

// Keep the in-memory publication and independent query recording policy.
// Reject every snapshot INSERT for one real cycle. There is no catalog
// fragment or system marker to reveal P(A,B) between matching endpoints.
func TestImpactIntervalLostPublication(t *testing.T) {
	p, fresh := boundarySetup(t)
	ctx := t.Context()
	for _, mode := range histfixture.Modes() {
		p.Switch(t, mode)
		c := fresh()
		var calls int64
		c.overrideStep("queries", func(_ context.Context, s *Snapshot) error {
			calls += 10
			s.Queries = publicationQuery(calls)
			return nil
		})
		if err := c.cycle(ctx, &fakeTicker{}); err != nil {
			t.Fatalf("first publication: %v", err)
		}
		first := c.LatestSnapshot()
		parent := boundaryTable(t, first, "p").RelID
		open := first.System.WALReadAt
		p.Noise(t, time.Now().UTC(), publicationQueryID)
		healthy := boundarySample(t, fresh(), 0, time.Time{})
		if open.IsZero() || !healthy.ObservedSince(parent, open) {
			t.Fatalf("%s a normal sample or a different database blocked a healthy restart", mode)
		}
		if _, err := p.Monitored.Exec(ctx, `ALTER TABLE public.p
			ATTACH PARTITION public.b FOR VALUES FROM (100) TO (200)`); err != nil {
			t.Fatal(err)
		}
		losePublication(t, c, historyPlacement(p, mode), first, parent)
		if _, err := p.Monitored.Exec(ctx,
			"ALTER TABLE public.p DETACH PARTITION public.b"); err != nil {
			t.Fatal(err)
		}
		restart := fresh()
		start := boundarySample(t, restart, 0, time.Time{})
		boundaryPersist(t, restart, start)
		third := fresh()
		again := boundarySample(t, third, 0, time.Time{})
		live := boundarySample(t, third, 0, again.CollectedAt.Add(time.Hour+time.Minute))
		if start.ObservedSince(parent, open) || again.ObservedSince(parent, open) ||
			live.ObservedSince(parent, open) || !live.ObservedSince(parent, again.System.WALReadAt) {
			t.Errorf("%s unpaired query evidence lost across restart or fresh start still held", mode)
		}
	}
}

func losePublication(t *testing.T, c *Collector, db *pgxpool.Pool, old *Snapshot, parent uint32) {
	t.Helper()
	ctx := t.Context()
	if _, err := db.Exec(ctx, `ALTER TABLE sage.snapshots
		ADD CONSTRAINT reject_publication CHECK(false) NOT VALID`); err != nil {
		t.Fatal(err)
	}
	failure := c.cycle(ctx, &fakeTicker{})
	if _, err := db.Exec(ctx, `ALTER TABLE sage.snapshots
		DROP CONSTRAINT reject_publication`); err != nil {
		t.Fatal(err)
	}
	s := c.LatestSnapshot()
	if failure == nil || !strings.Contains(failure.Error(), "reject_publication") ||
		c.Status().PersistFailures != 1 || c.Status().QueryStoreFailures != 0 ||
		s == nil || c.PreviousSnapshot() != old || len(s.Partitions) != 2 ||
		s.ObservedSince(parent, old.System.WALReadAt) {
		t.Fatalf("expected a published membership interruption and only snapshot loss: %v", failure)
	}
	var fragments, samples int
	err := histstore.Resolve(c.pool).QueryRow(ctx, `SELECT
		(SELECT count(*) FROM sage.snapshots s WHERE {db:s} AND s.collected_at=$1),
		(SELECT count(*) FROM sage.query_store q WHERE {db:q} AND q.captured_at>$2
			AND q.queryid=$3 AND q.calls=20)`, s.CollectedAt, old.CollectedAt, publicationQueryID).
		Scan(&fragments, &samples)
	if err != nil || fragments != 0 || samples != 1 {
		t.Fatalf("need zero saved fragments and one later query, got %d and %d: %v",
			fragments, samples, err)
	}
}
