package optimizer

import (
	"encoding/json"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/collector"
)

// Copy the actual identities and counts. Workload increments and elapsed
// time are modeled. Each observation gets its own table records.
func nextPriceSample(prior *collector.Snapshot, at time.Time) *collector.Snapshot {
	return &collector.Snapshot{
		CollectedAt: at, Tables: slices.Clone(prior.Tables), Indexes: prior.Indexes,
		Queries: prior.Queries, Partitions: slices.Clone(prior.Partitions),
		PartitionedIndexes: prior.PartitionedIndexes,
		System: collector.SystemStats{
			RelationStatsEpoch: prior.System.RelationStatsEpoch, WALReadAt: at.Add(time.Second),
		},
	}
}

func priceFixtureSQL(t *testing.T, pool *pgxpool.Pool, sql string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), sql); err != nil {
		t.Fatalf("set up pricing control: %v", err)
	}
}

// Current order is A, P, B, Q, C. P owns A and Q owns C. Observe both
// groups in each publication to make a global invalidation visible.
func groupOpening(t *testing.T, pool *pgxpool.Pool, end time.Time) *collector.Snapshot {
	t.Helper()
	setupDecisionPartition(t, pool)
	priceFixtureSQL(t, pool, `CREATE TABLE public.orders_other (LIKE public.orders);
		INSERT INTO public.orders_other VALUES (60000,1,'open',10);
		CREATE TABLE public.stable (LIKE public.orders) PARTITION BY RANGE (id);
		CREATE TABLE public.stable_leaf PARTITION OF public.stable DEFAULT;
		INSERT INTO public.stable VALUES (1,2,'open',30);
		ANALYZE public.orders_other; ANALYZE public.stable_leaf`)
	s := decisionSnapshot(t, pool, end, time.Hour, 0, true)
	s = nextPriceSample(s, end.Add(-priceSpan-time.Second))
	for _, name := range []string{"orders_other", "stable", "stable_leaf"} {
		x := fixtureCounters(t, pool, "public", name).Tables[0]
		if name == "stable" {
			x.Relkind = "p"
		}
		s.Tables = append(s.Tables, x)
	}
	s.Partitions = append(s.Partitions, collector.PartitionInfo{ParentSchema: "public",
		ParentTable: "stable", ChildSchema: "public", ChildTable: "stable_leaf"})
	s.ObserveRelations(nil)
	persistGroupOpening(t, pool, s, end)
	return s
}

func persistGroupOpening(t *testing.T, pool *pgxpool.Pool, s *collector.Snapshot, end time.Time) {
	t.Helper()
	storeDayOpening(t, pool, s, end)
	links, err := json.Marshal(s.Partitions)
	if err != nil {
		t.Fatal(err)
	}
	changeDecisionRows(t, pool, 1,
		"UPDATE sage.snapshots SET data=$1::jsonb WHERE category='partitions'", links)
}

// Include two fresh rollovers. The endpoint OIDs, links and epochs match.
// B's work during its membership would reverse the price comparison.
func priceAfterRoundTrip(t *testing.T, pool *pgxpool.Pool, end time.Time,
	change string) *collector.Snapshot {
	t.Helper()
	open := groupOpening(t, pool, end)
	added := nextPriceSample(open, end.Add(-23*time.Hour))
	if change == "membership" {
		priceFixtureSQL(t, pool, `ALTER TABLE public.orders_group
			ATTACH PARTITION public.orders_other FOR VALUES FROM (60000) TO (100000)`)
		added.Partitions = append(added.Partitions, collector.PartitionInfo{
			ParentSchema: "public", ParentTable: "orders_group",
			ChildSchema: "public", ChildTable: "orders_other"})
	} else if change == "counter" {
		if added.Tables[0].NTupIns < 50000 {
			t.Fatal("the initial load is missing")
		}
		added.Tables[0].NTupIns = 1000
	}
	added.ObserveRelations(open)
	heavy := nextPriceSample(added, end.Add(-3*time.Hour))
	heavy.Tables[2].NTupIns += 4000000
	heavy.Tables[0].NTupIns = open.Tables[0].NTupIns
	heavy.ObserveRelations(added)
	removed := nextPriceSample(heavy, end.Add(-2*time.Hour))
	if change == "membership" {
		priceFixtureSQL(t, pool, `ALTER TABLE public.orders_group
			DETACH PARTITION public.orders_other`)
		removed.Partitions = slices.Clone(open.Partitions)
	}
	removed.ObserveRelations(heavy)
	recent := nextPriceSample(removed, end.Add(-time.Hour))
	recent.ObserveRelations(removed)
	last := nextPriceSample(recent, end)
	for _, i := range []int{0, 4} {
		last.Tables[i].NTupIns += 1000
		last.Tables[i].SeqScan += 900
		last.Tables[i].SeqTupRead += 45000000
	}
	last.ObserveRelations(recent)
	return last
}

func TestImpactIntervalInterruptedGroup(t *testing.T) {
	for _, change := range []string{"stable", "membership", "counter"} {
		t.Run(change, func(t *testing.T) {
			pool := floorDatabase(t, false)
			end := decisionHour(t, pool)
			s := priceAfterRoundTrip(t, pool, end, change)
			a := decisionAdmission(t, pool, s)
			r, w := a.Rec, a.Rec.Worth
			if w == nil || w.SavedMsPerDay != 288000 || w.HoursSeen != 24 ||
				w.SizeBytes != 8192 || w.Basis != "whatif" {
				t.Fatalf("missing plan and hourly observations: %+v", w)
			}
			if change == "stable" {
				if !r.Validated || r.WhatIf != WhatIfVerified || w.WriteMsPerDay != 50 {
					t.Errorf("unchanged parent lost valid 1,000-insert day: %+v, %+v", a, w)
				}
			} else if r.Validated || r.WhatIf == WhatIfVerified ||
				w.WriteMsPerDay >= 0 || r.WhatIfReason == "" {
				t.Errorf("%s disappeared during daily reconstruction: %+v, %+v", change, a, w)
			}
			tc := baseContext(s, s.Tables[3], nil, true)
			o := pairedDecisionOptimizer(pool, 12)
			price := o.dayPrice(t.Context(), tc, IndexSpec{Method: "btree"}, plannerCosts{}, end)
			if tc.Table != "stable" || math.Abs(price-50) > 1e-7 {
				t.Errorf("isolated parent %q lost a continuous day: %g", tc.Table, price)
			}
		})
	}
}

// A legacy snapshot has counters but no certificate of uninterrupted
// history. Removing just that evidence must withdraw the price.
func TestImpactIntervalLegacyOpening(t *testing.T) {
	pool := floorDatabase(t, false)
	end := decisionHour(t, pool)
	storeDecisionOpening(t, pool, end)
	changeDecisionRows(t, pool, 2, `UPDATE sage.snapshots
		SET data=data-'relation_continuity' WHERE category='system'`)
	s := decisionSnapshot(t, pool, end, time.Hour, 5000, false)
	r := decisionAdmission(t, pool, s).Rec
	if r.Validated || r.WhatIf == WhatIfVerified || r.Worth == nil ||
		r.Worth.WriteMsPerDay >= 0 || r.WhatIfReason == "" {
		t.Fatalf("unmarked history established a daily price: %+v", r.Worth)
	}
}
