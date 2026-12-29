package optimizer

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
)

func indexActivity(rel string, oid uint32, entries int64) collector.IndexStats {
	return collector.IndexStats{
		SchemaName: "app", RelName: rel, IndexRelID: oid, IsValid: true,
		IdxScan: 5, IdxTupRead: entries,
	}
}

func TestIndexWorkPerTable(t *testing.T) {
	tbl := collector.TableStats{
		SchemaName: "app", RelName: "events", NTupIns: 50, IdxScan: 10,
		NTupUpd: 11, NTupHotUpd: 11,
	}
	a, b := indexActivity("events", 11, 150), indexActivity("events", 12, 50)
	foreign, invalid := a, b
	foreign.SchemaName, invalid.IsValid = "other", false
	for _, c := range []struct {
		name    string
		heap    int64
		idx     []collector.IndexStats
		missing bool
		want    float64
	}{
		{"index only", 0, []collector.IndexStats{a, b}, false, 20},
		{"mixed", 125, []collector.IndexStats{a, b}, false, 20},
		{"all heap", 200, []collector.IndexStats{a, b}, false, 20},
		{"more heap", 450, []collector.IndexStats{a, b}, false, 10},
		{"no index data", 50, nil, false, 50},
		{"other schema and invalid", 0, []collector.IndexStats{foreign, invalid}, false, 100},
		{"bad sample", 0, []collector.IndexStats{indexActivity("events", 33, -1)}, false, 100},
		{"unavailable", 0, []collector.IndexStats{a, b}, true, 100},
		{"no identity", 0, []collector.IndexStats{indexActivity("events", 0, 5)}, false, 100},
		{"duplicate", 0, []collector.IndexStats{a, a}, false, 25},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ts := tbl
			ts.IdxTupFetch = c.heap
			snap := &collector.Snapshot{Indexes: c.idx}
			if c.missing {
				snap.Unavailable = map[string]string{"indexes": "timeout"}
			}
			tc := baseContext(snap, ts, nil, false)
			if !tc.WriteRateKnown || tc.WriteRate != c.want {
				t.Errorf("rate %v known %t, want %v", tc.WriteRate, tc.WriteRateKnown, c.want)
			}
		})
	}
}

func TestIndexWorkPreservesImpactGate(t *testing.T) {
	o := New(nil, admissionConfig(), admitNoLog)
	// Both cases start with the same empty, newly indexed table.
	start := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	ts := collector.TableStats{SchemaName: "app", RelName: "ev", RelID: 8}
	idx := indexActivity("ev", 5, 0)
	idx.IdxScan = 0
	prev := &collector.Snapshot{CollectedAt: start, Tables: []collector.TableStats{ts},
		Indexes: []collector.IndexStats{idx}}
	prev.System.RelationStatsEpoch = start
	prev.ObserveRelations(nil)
	ts.NTupIns, ts.IdxScan = 50, 5
	measure := func(totals collector.TableStats) TableContext {
		snap := &collector.Snapshot{CollectedAt: start.Add(time.Hour), System: prev.System,
			Tables:  []collector.TableStats{totals},
			Indexes: []collector.IndexStats{indexActivity("ev", 5, 200)}}
		snap.ObserveRelations(prev)
		return baseContext(snap, snap.Tables[0], nil, false)
	}
	tc := measure(ts)
	if tc.WriteRate != 20 || tc.Workload != "oltp_read" || o.minImprovePct(tc) != 15 {
		t.Errorf("rate %v label %q minimum %v", tc.WriteRate, tc.Workload, o.minImprovePct(tc))
	}
	rec := Recommendation{WhatIf: WhatIfVerified, EstimatedImprovementPct: 14.99}
	got, refused := o.gateWriteImpact(rec, tc)
	if !refused || got.WhatIf != WhatIfRejected || !strings.Contains(got.WhatIfReason, "15.0%") ||
		strings.Contains(got.WhatIfReason, "20.0% index-maintaining writes") {
		t.Errorf("incorrect impact or reason: %+v", got)
	}
	rec.EstimatedImprovementPct = 15
	if got, refused = o.gateWriteImpact(rec, tc); refused || got.WhatIf != WhatIfVerified {
		t.Fatalf("exactly at floor: %+v refused %t", got, refused)
	}
	ts.IdxTupFetch = 200
	tc = measure(ts)
	if got := o.minImprovePct(tc); got != 10 {
		t.Errorf("enough heap reads: floor %v, want 10", got)
	}
}

func TestIndexWorkPartitionedLeaves(t *testing.T) {
	parent := collector.TableStats{SchemaName: "app", RelName: "p", Relkind: "p"}
	snap := &collector.Snapshot{
		Partitions: []collector.PartitionInfo{
			{ParentSchema: "app", ParentTable: "p", ChildSchema: "app", ChildTable: "a"},
			{ParentSchema: "app", ParentTable: "p", ChildSchema: "app", ChildTable: "b"},
		},
		Tables: []collector.TableStats{parent,
			{SchemaName: "app", RelName: "a", NTupIns: 5, NLiveTup: 5, IdxScan: 5, IdxTupFetch: 50},
			{SchemaName: "app", RelName: "b", NTupIns: 15, NLiveTup: 15, IdxScan: 5, SeqTupRead: 10}},
		Indexes: []collector.IndexStats{indexActivity("a", 11, 5), indexActivity("b", 12, 120),
			indexActivity("c", 13, 9999)},
	}
	got := baseContext(snap, parent, nil, true)
	if !got.WriteRateKnown || math.Abs(got.WriteRate-10) > 1e-9 || got.LiveTuples != 20 {
		t.Errorf("combined activity: rate %v known %t rows %v, want 10%% and 20 rows",
			got.WriteRate, got.WriteRateKnown, got.LiveTuples)
	}
	snap.Tables = snap.Tables[:2]
	if baseContext(snap, parent, nil, true).WriteRateKnown {
		t.Error("unseen partition must keep activity unknown")
	}
}
