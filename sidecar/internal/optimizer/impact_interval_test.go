package optimizer

import (
	"encoding/json"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
)

var impactStart = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

func impactSnap(age time.Duration) *collector.Snapshot {
	ts := collector.TableStats{
		SchemaName: "app", RelName: "events", RelID: 10, NLiveTup: 1_000_000,
		NTupIns: 500_000, IdxScan: 5, IdxTupFetch: 1_000_000,
	}
	idx := indexActivity("events", 11, 1_000_000)
	idx.IdxTupFetch = 1_000_000
	return &collector.Snapshot{
		CollectedAt: impactStart.Add(age),
		System:      collector.SystemStats{RelationStatsEpoch: impactStart.Add(-30 * 24 * time.Hour)},
		Tables:      []collector.TableStats{ts}, Indexes: []collector.IndexStats{idx},
	}
}

// Let the old revision run the assertions against its actual cumulative pricing.
// The collector owns the live observation, before a snapshot is published.
func observeImpact(prev, next *collector.Snapshot) {
	type observer interface{ ObserveRelations(*collector.Snapshot) }
	if s, ok := any(next).(observer); ok {
		s.ObserveRelations(prev)
	}
}

func impactContext(s *collector.Snapshot) TableContext {
	return baseContext(s, s.Tables[0], nil, s.Tables[0].Relkind == "p")
}

func impactPrice(tc TableContext) float64 {
	return tc.writePrice(nil, IndexSpec{Method: "btree"}, plannerCosts{})
}

func requireImpactHold(t *testing.T, tc TableContext) {
	t.Helper()
	o := New(nil, admissionConfig(), admitNoLog)
	if price := impactPrice(tc); price != -1 || o.minImprovePct(tc) != 15 {
		t.Errorf("price %.1f floor %.1f, want unknown price and 15%% floor",
			price, o.minImprovePct(tc))
	}
	rec := Recommendation{WhatIf: WhatIfVerified, EstimatedImprovementPct: 12, Validated: true}
	got, rejected := o.gateWriteImpact(rec, tc)
	if !rejected || got.WhatIf != WhatIfRejected || got.Validated ||
		!strings.Contains(got.WhatIfReason, "15.0%") {
		t.Errorf("12%% passed an uncertain window: %+v", got)
	}
	rec.EstimatedImprovementPct = 40
	got, rejected = o.gateWriteImpact(rec, tc)
	if rejected || got.WhatIf != WhatIfUnverified || got.Validated ||
		!strings.Contains(strings.ToLower(got.WhatIfReason), "window") {
		t.Errorf("keep the idea advisory with the missing window explained: %+v", got)
	}
}

func TestImpactIntervalNeedsObservedHistory(t *testing.T) {
	snap := impactSnap(0)
	// An old server can host a brand-new table. Its database clock alone
	// never establishes a usable write denominator, even on legacy input.
	requireImpactHold(t, impactContext(snap))
	observeImpact(nil, snap)
	requireImpactHold(t, impactContext(snap))
}

func TestImpactIntervalSubtractsRetainedReads(t *testing.T) {
	prev, next := impactSnap(0), impactSnap(2*time.Hour)
	prev.Tables[0].NTupIns, next.Tables[0].NTupIns = 0, 100_000
	observeImpact(nil, prev)
	observeImpact(prev, next)
	tc := impactContext(next)
	if !tc.WriteRateKnown || tc.WriteRate != 100 || tc.Workload != "oltp_write" ||
		tc.inserts != 100_000 || New(nil, admissionConfig(), admitNoLog).minImprovePct(tc) != 15 {
		t.Errorf("old reads leaked into a writes-only window: %+v", tc)
	}
	w := Worth{HoursSeen: 24, Beneficiaries: []Beneficiary{{CallsPerDay: 10}},
		SavedMsPerDay: 70_000, WriteMsPerDay: impactPrice(tc)}
	if math.Abs(w.WriteMsPerDay-60_000) > 1e-7 || !strings.Contains(w.Rejection(), "60 s") {
		t.Errorf("new writes should block this candidate: price %v reason %q",
			w.WriteMsPerDay, w.Rejection())
	}
}

func TestImpactIntervalMaturityAndOverlap(t *testing.T) {
	for _, age := range []time.Duration{time.Hour - time.Nanosecond, time.Hour} {
		for _, fetched := range []int64{0, 200_000} {
			prev, next := impactSnap(0), impactSnap(age)
			next.Tables[0].NTupIns += 50_000
			next.Tables[0].IdxScan += 2_000
			next.Tables[0].IdxTupFetch += fetched
			next.Indexes[0].IdxScan += 2_000
			next.Indexes[0].IdxTupRead += 200_000
			next.Indexes[0].IdxTupFetch += fetched
			observeImpact(nil, prev)
			observeImpact(prev, next)
			tc := impactContext(next)
			if !tc.WriteRateKnown || tc.WriteRate != 20 || tc.Workload != "oltp_read" {
				t.Errorf("age %s fetched %d, want 20%% of the new work: %+v", age, fetched, tc)
			}
			if age < time.Hour {
				requireImpactHold(t, tc)
				continue
			}
			want := 15.0
			if fetched > 0 {
				want = 10
			}
			got := New(nil, admissionConfig(), admitNoLog).minImprovePct(tc)
			if got != want || math.Abs(impactPrice(tc)-60_000) > 1e-7 {
				t.Errorf("fetched %d floor %v want %v, price %v", fetched, got, want, impactPrice(tc))
			}
		}
	}
}

func TestImpactIntervalBrokenEvidence(t *testing.T) {
	type snap = collector.Snapshot
	for name, breakIt := range map[string]func(*snap){
		"no database epoch": func(s *snap) { s.System.RelationStatsEpoch = time.Time{} },
		"reset":             func(s *snap) { s.System.RelationStatsEpoch = impactStart.Add(time.Hour) },
		"future epoch":      func(s *snap) { s.System.RelationStatsEpoch = s.CollectedAt.Add(time.Hour) },
		"clock reversed":    func(s *snap) { s.CollectedAt = impactStart.Add(-time.Minute) },
		"zero interval":     func(s *snap) { s.CollectedAt = impactStart },
		"heap replaced":     func(s *snap) { s.Tables[0].RelID++ },
		"index replaced":    func(s *snap) { s.Indexes[0].IndexRelID++ },
		"no identity":       func(s *snap) { s.Tables[0].RelID = 0 },
		"index disappeared": func(s *snap) { s.Indexes = nil },
		"index regressed":   func(s *snap) { s.Indexes[0].IdxTupRead-- },
		"heap regressed":    func(s *snap) { s.Tables[0].NTupIns = 100_000 },
		"negative":          func(s *snap) { s.Tables[0].SeqTupRead = -1 },
		"hot skew":          func(s *snap) { s.Tables[0].NTupHotUpd = 1 },
		"duplicate":         func(s *snap) { s.Indexes = append(s.Indexes, s.Indexes[0]) },
		"unavailable":       func(s *snap) { s.Unavailable = map[string]string{"indexes": "timeout"} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			prev, next := impactSnap(0), impactSnap(2*time.Hour)
			next.Tables[0].NTupIns += 100_000
			breakIt(next)
			observeImpact(nil, prev)
			observeImpact(prev, next)
			requireImpactHold(t, impactContext(next))
		})
	}
}

func TestImpactIntervalObjectResetAndRecovery(t *testing.T) {
	for _, key := range []string{"stats_reset", "index_stats_reset"} {
		t.Run(key, func(t *testing.T) {
			prev, next, recovered := impactSnap(0), impactSnap(2*time.Hour), impactSnap(3*time.Hour)
			raw, err := json.Marshal(map[string]time.Time{key: impactStart.Add(time.Hour)})
			if err != nil {
				t.Fatal(err)
			}
			for _, snap := range []*collector.Snapshot{next, recovered} {
				if err := json.Unmarshal(raw, &snap.Tables[0]); err != nil {
					t.Fatal(err)
				}
				snap.Tables[0].NTupIns += 100_000 // counters regrew beyond the previous reading
			}
			observeImpact(nil, prev)
			observeImpact(prev, next)
			tc := impactContext(next)
			if tc.WriteRateKnown {
				t.Errorf("mixed epochs read as known: %.2f%%", tc.WriteRate)
			}
			requireImpactHold(t, tc)
			recovered.Tables[0].NTupIns += 5000
			observeImpact(next, recovered)
			tc = impactContext(recovered)
			if !tc.WriteRateKnown || tc.WriteRate != 100 || math.Abs(impactPrice(tc)-6000) > 1e-7 {
				t.Errorf("fresh same-epoch hour did not recover: %+v", tc)
			}
		})
	}
}

func TestImpactIntervalLeafWindows(t *testing.T) {
	prev, next := impactSnap(0), impactSnap(2*time.Hour)
	for _, s := range []*collector.Snapshot{prev, next} {
		s.Tables = append([]collector.TableStats{
			{SchemaName: "app", RelName: "p", RelID: 50, Relkind: "p"}}, s.Tables...)
		s.Partitions = []collector.PartitionInfo{
			{ParentSchema: "app", ParentTable: "p", ChildSchema: "app", ChildTable: "events"},
			{ParentSchema: "app", ParentTable: "p", ChildSchema: "app", ChildTable: "new"},
		}
	}
	next.Tables = append(next.Tables, collector.TableStats{
		SchemaName: "app", RelName: "new", RelID: 70, NLiveTup: 5, NTupIns: 5})
	observeImpact(nil, prev)
	observeImpact(prev, next)
	tc := impactContext(next)
	if tc.WriteRateKnown || tc.LiveTuples != 1_000_005 {
		t.Errorf("keep size but decline mixed-age activity: %+v", tc)
	}
	requireImpactHold(t, tc)
}

func TestImpactIntervalConcurrentRollover(t *testing.T) {
	prev := impactSnap(0)
	observeImpact(nil, prev)
	for h := 1; h <= 5; h++ {
		next := impactSnap(time.Duration(h) * time.Hour)
		next.Tables[0].NTupIns += int64(5000 * h)
		observeImpact(prev, next)
		prev = next
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			tc := impactContext(prev)
			if tc.WriteRate != 100 || tc.writeDays > 2.0/24 ||
				math.Abs(impactPrice(tc)-6000) > 1e-7 {
				t.Errorf("rolled window: age %v rate %v price %v", tc.writeDays,
					tc.WriteRate, impactPrice(tc))
			}
		})
	}
	wg.Wait()
	if prev.Tables[0].NTupIns != 525_000 || prev.Indexes[0].IdxTupRead != 1_000_000 {
		t.Fatal("observations must leave the cumulative snapshot intact")
	}
}
