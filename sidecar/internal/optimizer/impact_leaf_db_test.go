package optimizer

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/collector"
)

// Real local indexes and OIDs. Model the index set above shared_buffers
// and the updates as HOT on the proposed key. The controlled 60% gain
// on 200,000 ms of reads buys at most 60,000 ms of extra maintenance.
func TestImpactIntervalLocalIndexes(t *testing.T) {
	pool := floorDatabase(t, false)
	end := decisionHour(t, pool)
	setupDecisionPartition(t, pool)
	changeDecisionRows(t, pool, 24, `UPDATE sage.query_rollup_hourly
		SET exec_ms=CASE WHEN hour<$1 THEN 10000 ELSE 5000 END WHERE queryid=12`,
		end.Add(-8*time.Hour))
	changeDecisionRows(t, pool, 24, `UPDATE sage.query_rollup_coverage c
		SET sampled_exec_ms=20000+r.exec_ms, db_exec_ms=20000+r.exec_ms
		FROM sage.query_rollup_hourly r WHERE r.queryid=12 AND r.hour=c.hour`)
	without := localChangeDay(t, pool, end, 0, false)
	checkLocalDecision(t, decisionAdmission(t, pool, without), 50000)
	priceFixtureSQL(t, pool, `CREATE INDEX leaf_total ON public.orders_leaf (total);
		CREATE INDEX leaf_status ON public.orders_leaf (status);
		CREATE INDEX leaf_id ON public.orders_leaf (id)`)
	for _, recovered := range []bool{false, true} {
		with := localChangeDay(t, pool, end, 3, recovered)
		checkLocalDecision(t, decisionAdmission(t, pool, with), 200000)
		if !recovered {
			heap := baseContext(with, with.Tables[0], nil, false)
			price := pairedDecisionOptimizer(pool, 12).dayPrice(t.Context(),
				heap, IndexSpec{Method: "btree"}, plannerCosts{}, end)
			if heap.IndexCount != 3 || math.Abs(price-200000) > 1e-7 {
				t.Errorf("standalone heap price %g with %d indexes", price, heap.IndexCount)
			}
		}
	}
}

func localChangeDay(t *testing.T, pool *pgxpool.Pool, end time.Time,
	n int, recovered bool) *collector.Snapshot {
	t.Helper()
	raw := decisionSnapshot(t, pool, end, time.Hour, 0, true)
	start := nextPriceSample(raw, end.Add(-priceSpan))
	if len(start.Indexes) != n {
		t.Fatalf("got %d indexes on leaf, want %d", len(start.Indexes), n)
	}
	for _, ix := range start.Indexes {
		if !ix.IsValid || ix.IndexRelID == 0 || !strings.Contains(ix.IndexDef, "USING btree") {
			t.Fatalf("invalid local B-tree control: %+v", ix)
		}
	}
	start.Tables[0].IndexBytes = 1 << 50
	start.ObserveRelations(nil)
	last := nextPriceSample(start, end)
	last.Tables[0].NTupUpd += 1000000
	last.Tables[0].NTupHotUpd += 1000000
	if recovered {
		persistGroupOpening(t, pool, start, end)
		recent := nextPriceSample(start, end.Add(-time.Hour))
		recent.Tables[0].NTupUpd += 990000
		recent.Tables[0].NTupHotUpd += 990000
		recent.ObserveRelations(nil)
		start = recent
	}
	last.ObserveRelations(start)
	parent := baseContext(last, last.Tables[1], nil, true)
	if parent.IndexCount != 0 || len(parent.Indexes) != 0 || parent.hot == 0 {
		t.Fatalf("physical maintenance must stay separate from parent definitions: %+v", parent)
	}
	return last
}

func checkLocalDecision(t *testing.T, a Admission, expected float64) {
	t.Helper()
	r, w := a.Rec, a.Rec.Worth
	if w == nil || w.HoursSeen != 24 || math.Abs(w.SavedMsPerDay-120000) > 1e-7 ||
		math.Abs(w.WriteMsPerDay-expected) > 1e-7 || w.SizeBytes != 8192 {
		t.Errorf("expected 120,000 ms saved and %g maintenance: %+v", expected, w)
	}
	if expected == 50000 {
		if a.Outcome != AdmitAccepted || !r.Validated || r.WhatIf != WhatIfVerified {
			t.Errorf("unindexed leaf lost its qualifying plan: %+v", a)
		}
	} else if a.Outcome != AdmitRejected || r.Validated || r.WhatIf != WhatIfRejected {
		t.Errorf("extra local maintenance should reverse the comparison: %+v", a)
	}
}

// The one logical index has a physical member on each leaf. Only A
// maintains two more local indexes. No aggregate count can stand in for
// the distribution of the HOT updates.
func TestImpactIntervalUnevenHOT(t *testing.T) {
	for _, a := range []int64{0, 1000, 9000, 10000} {
		open := impactParent(0, true)
		open.Indexes = []collector.IndexStats{
			indexActivity("a", 31, 0), indexActivity("a", 32, 0),
			indexActivity("a", 33, 0), indexActivity("b", 34, 0),
		}
		open.Indexes[0].ParentIndexOID, open.Indexes[3].ParentIndexOID = 30, 30
		open.PartitionedIndexes = []collector.PartitionedIndex{{
			IndexRelID: 30, SchemaName: "app", RelName: "p", IndexRelName: "p_id", IsValid: true,
		}}
		open.ObserveRelations(nil)
		next := nextPriceSample(open, open.CollectedAt.Add(time.Hour))
		for i, updates := range []int64{a, 10000 - a} {
			next.Tables[i+1].NTupUpd, next.Tables[i+1].NTupHotUpd = updates, updates
		}
		next.ObserveRelations(open)
		tc := impactContext(next)
		tc.PGMajor = 19
		btree := impactPrice(tc)
		brin := tc.writePrice(nil, IndexSpec{Method: "brin"}, plannerCosts{})
		want := float64(4*a+2*(10000-a)) * .05 * 24
		if tc.IndexCount != 1 || tc.hot != 10000 || math.Abs(btree-want) > 1e-7 || brin != 0 {
			t.Errorf("A has %d HOT updates, logical count %d, B-tree %g want %g, BRIN %g",
				a, tc.IndexCount, btree, want, brin)
		}
	}
}
