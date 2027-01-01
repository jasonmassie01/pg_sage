package optimizer

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
)

// A day of query execution samples is no evidence of a day of table writes.
// Require the real admission pipeline to keep useful plan evidence advisory.
func TestImpactIntervalWorthWithoutStart(t *testing.T) {
	pool := floorDatabase(t, true)
	dayOfQueries(t, pool, &collector.Snapshot{}, 11)
	snap := floorSnapshot()
	snap.CollectedAt = time.Now().UTC()
	snap.System.RelationStatsEpoch = snap.CollectedAt.Add(-24 * time.Hour)
	o := floorOptimizer(pool)
	tc, ok, err := o.TableContext(t.Context(), snap, "public.orders")
	if err != nil || !ok {
		t.Fatalf("context %t: %v", ok, err)
	}
	a := o.Admit(t.Context(), Recommendation{IndexType: "btree",
		DDL: "CREATE INDEX CONCURRENTLY orders_customer ON public.orders (customer_id)"}, tc)
	r := a.Rec
	if a.Outcome != AdmitAccepted || r.Validated || r.WhatIf != WhatIfUnverified ||
		r.Worth == nil || r.Worth.HoursSeen != 24 || r.Worth.WriteMsPerDay != -1 ||
		r.WhatIfMeasured < 1 || !strings.Contains(r.WhatIfReason, "window") {
		t.Fatalf("expected advisory only with a measured plan and unknown writes: %+v", a)
	}
}

// A global epoch can be the same even when the per-relation evidence is not.
// A transient regression must invalidate the period even when the value rose
// from the start and unnoticed growth in a second index masks that fall.
func TestImpactIntervalObservationBreak(t *testing.T) {
	for name, change := range map[string]func(*collector.Snapshot){
		"partial tables": func(s *collector.Snapshot) {
			s.Unavailable = map[string]string{"tables": "could not read tables"}
		},
		"counter drop masked": func(s *collector.Snapshot) {
			s.Indexes[0].IdxTupRead -= 1
			s.Indexes[1].IdxTupRead += 100
		},
		"too many hot updates since baseline": func(s *collector.Snapshot) {
			s.Tables[0].NTupHotUpd += 50
		},
		"duplicate table": func(s *collector.Snapshot) {
			s.Tables = append(s.Tables, s.Tables[0])
		},
		"switched replica": func(s *collector.Snapshot) { s.System.IsReplica = true },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var prev *collector.Snapshot
			for step := int64(0); step <= 2; step++ {
				next := impactSnap(time.Duration(step) * 30 * time.Minute)
				next.Tables[0].NTupIns += 30_000 * step
				next.Tables[0].NTupUpd = 100 + 10*step
				next.Indexes[0].IdxTupRead += 100
				next.Indexes = append(next.Indexes, indexActivity("events", 12, 500))
				if step == 0 {
					next.Indexes[0].IdxTupRead -= 20
				}
				if step == 2 {
					change(next)
				}
				observeImpact(prev, next)
				prev = next
			}
			requireImpactHold(t, impactContext(prev))
		})
	}
}

// An unreadable sample cannot seed a later price. A fresh full hour can.
func TestImpactIntervalIncompleteBaseline(t *testing.T) {
	first, second, third := impactSnap(0), impactSnap(time.Hour), impactSnap(2*time.Hour)
	first.Unavailable = map[string]string{"indexes": "read failed"}
	second.Tables[0].NTupIns += 100_000
	third.Tables[0].NTupIns += 120_000
	observeImpact(nil, first)
	observeImpact(first, second)
	requireImpactHold(t, impactContext(second))
	observeImpact(second, third)
	got := impactContext(third)
	if !got.WriteRateKnown || got.WriteRate != 100 || math.Abs(impactPrice(got)-24000) > 1e-7 {
		t.Fatalf("expected 20,000 new writes over the complete hour: %+v", got)
	}
}

func TestImpactIntervalMixedLeafAges(t *testing.T) {
	var prev *collector.Snapshot
	for step := 0; step <= 2; step++ {
		cur := impactSnap(time.Duration(step) * time.Hour)
		cur.Tables = append([]collector.TableStats{
			{SchemaName: "app", RelName: "p", RelID: 50, Relkind: "p"}}, cur.Tables...)
		cur.Partitions = []collector.PartitionInfo{
			{ParentSchema: "app", ParentTable: "p", ChildSchema: "app", ChildTable: "events"},
			{ParentSchema: "app", ParentTable: "p", ChildSchema: "app", ChildTable: "recent"},
		}
		if step > 0 {
			cur.Tables = append(cur.Tables, collector.TableStats{SchemaName: "app", RelName: "recent",
				RelID: 70, NLiveTup: 5, NTupIns: 5})
		}
		cur.Tables[1].NTupIns += int64(5_000 * step)
		observeImpact(prev, cur)
		if step == 1 {
			requireImpactHold(t, impactContext(cur))
		}
		prev = cur
	}
	got := impactContext(prev)
	if !got.WriteRateKnown || got.WriteRate != 100 || got.LiveTuples != 1_000_005 ||
		math.Abs(impactPrice(got)-6000) > 1e-7 {
		t.Fatalf("only the last hour is shared by both leaves: %+v", got)
	}
}

// An index cannot have two owners. Neither order of rows may give the
// apparent first owner a usable price or seed the next period.
func TestImpactIntervalDuplicateOwner(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		prev, mixed, after := impactSnap(0), impactSnap(time.Hour), impactSnap(2*time.Hour)
		mixed.Tables[0].NTupIns += 100
		after.Tables[0].NTupIns += 200
		mixed.Tables = append(mixed.Tables, collector.TableStats{
			SchemaName: "app", RelName: "other", RelID: 20})
		duplicate := mixed.Indexes[0]
		duplicate.RelName = "other"
		mixed.Indexes = append(mixed.Indexes, duplicate)
		if reverse {
			mixed.Indexes[0], mixed.Indexes[1] = mixed.Indexes[1], mixed.Indexes[0]
		}
		prev.ObserveRelations(nil)
		mixed.ObserveRelations(prev)
		requireImpactHold(t, impactContext(mixed))
		after.ObserveRelations(mixed)
		requireImpactHold(t, impactContext(after))
	}
}

// Each leaf's counters fit int64. Their sum may not. A wrapped read
// denominator or write count cannot qualify a partitioned recommendation.
func TestImpactIntervalLeafOverflow(t *testing.T) {
	for _, field := range []string{"read", "write", "hot"} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			before, after := impactSnap(0), impactSnap(time.Hour)
			for _, s := range []*collector.Snapshot{before, after} {
				s.Tables = []collector.TableStats{
					{SchemaName: "app", RelName: "p", RelID: 50, Relkind: "p"},
					{SchemaName: "app", RelName: "a", RelID: 51, NLiveTup: 5},
					{SchemaName: "app", RelName: "b", RelID: 52, NLiveTup: 10},
				}
				s.Indexes = nil
				s.Partitions = []collector.PartitionInfo{
					{ParentSchema: "app", ParentTable: "p", ChildSchema: "app", ChildTable: "a"},
					{ParentSchema: "app", ParentTable: "p", ChildSchema: "app", ChildTable: "b"},
				}
			}
			for i, n := range []int64{math.MaxInt64, 1} {
				row := &after.Tables[i+1]
				row.SeqScan, row.NTupIns = 1, 1
				switch field {
				case "read":
					row.SeqTupRead = n
				case "write":
					row.NTupIns = n
				case "hot":
					row.NTupUpd, row.NTupHotUpd = n, n
				}
			}
			before.ObserveRelations(nil)
			after.ObserveRelations(before)
			tc := impactContext(after)
			if tc.LiveTuples != 15 || tc.WriteRateKnown {
				t.Errorf("need accurate size but unknown rate, rows %d, rate %g",
					tc.LiveTuples, tc.WriteRate)
			}
			requireImpactHold(t, tc)
		})
	}
}
