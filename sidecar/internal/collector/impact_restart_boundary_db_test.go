package collector

import (
	"context"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/histstore"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/testsupport/histfixture"
)

// Make only the decreasing/regrowing counter synthetic. The partition
// membership, object IDs, collector steps, publication and store are real.
func boundarySample(t *testing.T, c *Collector, inserts int64, after time.Time) *Snapshot {
	t.Helper()
	if !after.IsZero() {
		c.now = func() time.Time { return after }
	}
	c.overrideStep("tables", func(ctx context.Context, s *Snapshot) error {
		if !after.IsZero() {
			s.CollectedAt = after
		}
		var err error
		s.Tables, err = c.collectTables(ctx)
		for i := range s.Tables {
			row := &s.Tables[i]
			if row.SchemaName == "public" && row.RelName == "falling" {
				row.NTupIns = inserts
			}
		}
		return err
	})
	s := collectAndPublish(t, c)
	if !s.Available("tables") || !s.Available("indexes") ||
		!s.Available("partitions") || s.System.RelationStatsEpoch.IsZero() {
		t.Fatalf("collection was incomplete: %v", s.Unavailable)
	}
	if after.IsZero() {
		assertFirstPublication(t, c, s)
	}
	return s
}

func assertFirstPublication(t *testing.T, c *Collector, s *Snapshot) {
	t.Helper()
	latest, prev := c.SnapshotPair()
	if latest != s || prev != nil || s.System.Interval != nil ||
		s.System.WALReadAt.Before(s.CollectedAt) || s.System.DeadlocksKnown {
		t.Fatal("startup recovery changed published system freshness")
	}
	for _, ts := range s.Tables {
		d, entries, elapsed := ts.Activity(0)
		if elapsed != 0 || !ts.ActivityStart().IsZero() || d.NTupIns != 0 || entries != 0 {
			t.Fatalf("%s imported a live interval at startup: %v", ts.RelName, elapsed)
		}
	}
}

func boundaryTable(t *testing.T, s *Snapshot, name string) TableStats {
	t.Helper()
	for _, ts := range s.Tables {
		if ts.SchemaName == "public" && ts.RelName == name && ts.RelID != 0 {
			return ts
		}
	}
	t.Fatalf("missing public.%s", name)
	return TableStats{}
}

func boundaryPersist(t *testing.T, c *Collector, s *Snapshot) {
	t.Helper()
	if err := c.persist(t.Context(), s); err != nil {
		t.Fatalf("persist observed catalog: %v", err)
	}
}

func boundarySetup(t *testing.T) (*histfixture.Pair, func() *Collector) {
	t.Helper()
	p := histfixture.NewPair(t)
	if _, err := p.Monitored.Exec(t.Context(), `CREATE TABLE public.p (id int)
		PARTITION BY RANGE (id);
		CREATE TABLE public.a PARTITION OF public.p FOR VALUES FROM (0) TO (100);
		CREATE TABLE public.b (id int);
		CREATE TABLE public.falling (id int);
		CREATE TABLE public.stable (id int PRIMARY KEY);
		INSERT INTO public.p VALUES (1);
		INSERT INTO public.b VALUES (101);
		INSERT INTO public.stable VALUES (1)`); err != nil {
		t.Fatal(err)
	}
	if err := testdb.FlushIdleSessions(t.Context(), p.Monitored); err != nil {
		t.Fatal(err)
	}
	v := serverVersion(t, p.Monitored)
	return p, func() *Collector { return New(p.Monitored, testConfig(), v, noopLog) }
}

// The only observed changes occur across actual collector replacements.
// A comparison of the first and last endpoints cannot see either change.
func TestImpactIntervalRestartBoundary(t *testing.T) {
	p, fresh := boundarySetup(t)
	for _, mode := range histfixture.Modes() {
		p.Switch(t, mode)
		first := fresh()
		open := boundarySample(t, first, 100000, time.Time{})
		boundaryPersist(t, first, open)
		if _, err := p.Monitored.Exec(t.Context(), `ALTER TABLE public.p
			ATTACH PARTITION public.b FOR VALUES FROM (100) TO (200)`); err != nil {
			t.Fatal(err)
		}
		second := fresh()
		joined := boundarySample(t, second, 1000, time.Time{})
		boundaryPersist(t, second, joined)
		if _, err := p.Monitored.Exec(t.Context(),
			"ALTER TABLE public.p DETACH PARTITION public.b"); err != nil {
			t.Fatal(err)
		}
		third := fresh()
		left := boundarySample(t, third, 105000, time.Time{})
		if len(open.Partitions) != 1 || len(joined.Partitions) != 2 || len(left.Partitions) != 1 ||
			!joined.System.RelationStatsEpoch.Equal(open.System.RelationStatsEpoch) ||
			!left.System.RelationStatsEpoch.Equal(joined.System.RelationStatsEpoch) {
			t.Fatalf("%s needs an observed attach and detach under a constant epoch", mode)
		}
		checkBoundaryDecisions(t, open, joined, false)
		checkBoundaryDecisions(t, open, left, false)
		parent := boundaryTable(t, left, "p")
		if left.ObservedSince(parent.RelID, joined.System.WALReadAt) {
			t.Errorf("%s the second restart missed the detachment", mode)
		}
		after := left.CollectedAt.Add(time.Hour + time.Minute)
		live := boundarySample(t, third, 105007, after)
		checkBoundaryDecisions(t, open, live, false)
		checkBoundaryDecisions(t, left, live, true)
		falling := boundaryTable(t, live, "falling")
		d, _, elapsed := falling.Activity(0)
		if d.NTupIns != 7 || elapsed < time.Hour || live.System.Interval == nil ||
			third.PreviousSnapshot() != left {
			t.Fatalf("%s first fresh delta: %d over %v", mode, d.NTupIns, elapsed)
		}
	}
}

func checkBoundaryDecisions(t *testing.T, prior, sample *Snapshot, recovered bool) {
	t.Helper()
	for _, name := range []string{"p", "a", "b", "falling", "stable"} {
		before, now := boundaryTable(t, prior, name), boundaryTable(t, sample, name)
		if before.RelID != now.RelID {
			t.Fatalf("%s changed OID from %d to %d", name, before.RelID, now.RelID)
		}
		want := recovered || name == "stable"
		if got := sample.ObservedSince(now.RelID, prior.System.WALReadAt); got != want {
			t.Errorf("%s at %v from %v: comparable %t, want %t",
				name, sample.CollectedAt, prior.CollectedAt, got, want)
		}
	}
}

// Never skip a broken last publication and take an older intact one.
// A later fully observed start must still recover without another restart.
func TestImpactIntervalRestartIncomplete(t *testing.T) {
	p, fresh := boundarySetup(t)
	for _, missing := range []string{"tables", "indexes", "partitions"} {
		p.Switch(t, histstore.ModeMonitored)
		old := fresh()
		first := boundarySample(t, old, 10, time.Time{})
		boundaryPersist(t, old, first)
		latest := collectAndPublish(t, old)
		boundaryPersist(t, old, latest)
		tag, err := p.Monitored.Exec(t.Context(), `DELETE FROM sage.snapshots
			WHERE collected_at=$1 AND category=$2`, latest.CollectedAt, missing)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("remove %s: %v, %v", missing, tag, err)
		}
		c := fresh()
		start := boundarySample(t, c, 100, time.Time{})
		id := boundaryTable(t, start, "stable").RelID
		at := start.CollectedAt.Add(time.Hour + time.Minute)
		live := boundarySample(t, c, 105, at)
		if start.ObservedSince(id, first.System.WALReadAt) ||
			live.ObservedSince(id, first.System.WALReadAt) ||
			!live.ObservedSince(id, start.System.WALReadAt) {
			t.Errorf("missing %s left an earlier opening eligible or blocked a fresh one", missing)
		}
	}
}

// A complete last sample (including compact deltas) preserves the stable
// relation. A corrupt or excessively large last sample must suspend it,
// even when an earlier complete sample remains available.
func TestImpactIntervalRestartEvidence(t *testing.T) {
	p, fresh := boundarySetup(t)
	damaged := []struct{ name, sql string }{
		{"no system", `DELETE FROM sage.snapshots
            WHERE collected_at=$1 AND category='system'`},
		{"ambiguous", `INSERT INTO sage.snapshots (collected_at,category,data,base_id)
            SELECT collected_at,category,data,base_id FROM sage.snapshots
            WHERE collected_at=$1 AND category='indexes'`},
		{"oversized", `UPDATE sage.snapshots SET base_id=NULL,
            data=(SELECT jsonb_agg(NULL::int) FROM generate_series(1,65537))
            WHERE collected_at=$1 AND category='partitions'`},
		{"invalid", `UPDATE sage.snapshots SET base_id=NULL,
            data='{"missing":"expected an array"}'::jsonb
            WHERE collected_at=$1 AND category='indexes'`},
	}
	for _, damage := range damaged {
		p.Switch(t, histstore.ModeMonitored)
		c := fresh()
		start := boundarySample(t, c, 5, time.Time{})
		boundaryPersist(t, c, start)
		last := collectAndPublish(t, c)
		boundaryPersist(t, c, last)
		id := boundaryTable(t, start, "stable").RelID
		var compact bool
		err := p.Monitored.QueryRow(t.Context(), `SELECT EXISTS (
            SELECT 1 FROM sage.snapshots WHERE collected_at=$1 AND base_id IS NOT NULL
            AND category IN ('tables','indexes','partitions'))`, last.CollectedAt).Scan(&compact)
		if err != nil || !compact {
			t.Fatalf("need a delta for the second observation: %t, %v", compact, err)
		}
		if !boundarySample(t, fresh(), 6, time.Time{}).ObservedSince(id, start.System.WALReadAt) {
			t.Fatalf("unchanged table lost during recovery of a compact observation")
		}
		tag, err := p.Monitored.Exec(t.Context(), damage.sql, last.CollectedAt)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("arrange %s: %v, %v", damage.name, tag, err)
		}
		if boundarySample(t, fresh(), 7, time.Time{}).ObservedSince(id, start.System.WALReadAt) {
			t.Errorf("trusted %s evidence across restart", damage.name)
		}
	}
}
