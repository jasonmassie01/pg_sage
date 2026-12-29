package collector

import (
	"context"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/testdb"
)

// Use actual partition DDL, per-leaf inserts and collector publications.
// Only the elapsed time is controlled. An already-observed table must
// neither donate its old rows on attach nor strand the other leaf.
func TestImpactIntervalLivePartitions(t *testing.T) {
	pool, c := resetEvidencePool(t)
	clock := time.Now().UTC().Add(time.Minute)
	c.now = func() time.Time { return clock }
	c.overrideStep("tables", func(ctx context.Context, s *Snapshot) error {
		s.CollectedAt = clock
		var err error
		s.Tables, err = c.collectTables(ctx)
		return err
	})
	read := func(after time.Duration, sql string) *Snapshot {
		t.Helper()
		if _, err := pool.Exec(t.Context(), sql); err != nil {
			t.Fatalf("change live membership or rows: %v", err)
		}
		if err := testdb.FlushIdleSessions(t.Context(), pool); err != nil {
			t.Fatal(err)
		}
		clock = clock.Add(after)
		return collectAndPublish(t, c)
	}
	start := read(0, `CREATE TABLE public.items (id int) PARTITION BY RANGE(id);
		CREATE TABLE public.a PARTITION OF public.items FOR VALUES FROM (0) TO (100);
		CREATE TABLE public.b (id int);
		INSERT INTO public.items VALUES (1),(2),(3);
		INSERT INTO public.b SELECT g FROM generate_series(100,119) g`)
	checkLiveMembership(t, start, 1, 0, 3, 20, 0, 0)
	attached := read(30*time.Minute, `INSERT INTO public.items VALUES (4),(5);
		INSERT INTO public.b SELECT g FROM generate_series(120,124) g;
		ALTER TABLE public.items ATTACH PARTITION public.b FOR VALUES FROM (100) TO (200)`)
	checkLiveMembership(t, attached, 2, 0, 5, 25, 0, 0)
	common := read(time.Hour, "INSERT INTO public.items VALUES (6),(7),(125),(126),(127)")
	checkLiveMembership(t, common, 2, time.Hour, 7, 28, 2, 3)
	alone := read(30*time.Minute, "ALTER TABLE public.items DETACH PARTITION public.b")
	checkLiveMembership(t, alone, 1, 0, 7, 28, 0, 0)
	next := read(time.Hour, "INSERT INTO public.items VALUES (8)")
	checkLiveMembership(t, next, 1, time.Hour, 8, 28, 1, 0)
}

func checkLiveMembership(t *testing.T, s *Snapshot, links int, age time.Duration,
	a, b, da, db int64) {
	t.Helper()
	if !s.Available("partitions") || len(s.Partitions) != links {
		t.Fatalf("want %d links, got %+v, unavailable %v", links, s.Partitions, s.Unavailable)
	}
	want := map[string][2]int64{"items": {}, "a": {a, da}, "b": {b, db}}
	for _, ts := range s.Tables {
		n, ok := want[ts.RelName]
		if !ok || ts.SchemaName != "public" {
			continue
		}
		delta, _, got := ts.Activity(0)
		var start time.Time
		if age != 0 {
			start = s.CollectedAt.Add(-age)
		}
		if ts.NTupIns != n[0] || delta.NTupIns != n[1] || got != age ||
			!ts.ActivityStart().Equal(start) {
			t.Errorf("%s: total %d delta %d in %v from %v, want %d %d in %v from %v",
				ts.RelName, ts.NTupIns, delta.NTupIns, got, ts.ActivityStart(), n[0], n[1], age, start)
		}
		delete(want, ts.RelName)
	}
	if len(want) != 0 {
		t.Fatalf("missing published relations: %v", want)
	}
}

// Keyset scans can see an incomplete or inconsistent set of links.
// Such a result cannot certify any member's start. The next complete
// observation starts afresh and a later common hour becomes usable.
func TestImpactIntervalBrokenMembership(t *testing.T) {
	edge := PartitionInfo{ParentSchema: "app", ParentTable: "p",
		ChildSchema: "app", ChildTable: "c"}
	for _, fault := range []string{"parent missing", "child missing", "duplicate", "cycle"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			var prior *Snapshot
			for i := range 4 {
				s := &Snapshot{CollectedAt: time.Unix(3600*int64(i+1), 0),
					System: SystemStats{RelationStatsEpoch: time.Unix(1, 0)},
					Tables: []TableStats{
						{SchemaName: "app", RelName: "p", RelID: 10, Relkind: "p"},
						{SchemaName: "app", RelName: "c", RelID: 11, NTupIns: int64(i)},
					},
					Partitions: []PartitionInfo{edge}}
				if i == 1 {
					switch fault {
					case "parent missing":
						s.Tables = s.Tables[1:]
					case "child missing":
						s.Tables = s.Tables[:1]
					case "duplicate":
						s.Partitions = append(s.Partitions, edge)
					case "cycle":
						s.Partitions[0].ChildTable = "p"
					}
				}
				s.ObserveRelations(prior)
				for _, ts := range s.Tables {
					if i < 3 && !ts.ActivityStart().IsZero() ||
						i == 3 && !ts.ActivityStart().Equal(prior.CollectedAt) {
						t.Errorf("step %d: %s opened at %v", i, ts.RelName, ts.ActivityStart())
					}
				}
				prior = s
			}
		})
	}
}
