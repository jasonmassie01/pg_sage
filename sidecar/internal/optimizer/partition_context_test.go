package optimizer

import (
	"github.com/pg-sage/sidecar/internal/collector"
	"testing"
)

func TestPartitionContextUsesAttachedLeafActivityOnce(t *testing.T) {
	parent := collector.TableStats{SchemaName: "app", RelName: "p", RelTuples: 101, Relkind: "p"}
	snap := &collector.Snapshot{
		Partitions: []collector.PartitionInfo{{ParentSchema: "app", ParentTable: "p",
			ChildSchema: "app", ChildTable: "a"}, {ParentSchema: "app", ParentTable: "p",
			ChildSchema: "app", ChildTable: "b"}},
		Tables: []collector.TableStats{parent,
			{SchemaName: "app", RelName: "a", RelTuples: 8, NTupIns: 15, IndexBytes: 110},
			{SchemaName: "app", RelName: "b", NLiveTup: 94, NTupIns: 71, IndexBytes: 11}},
		PartitionedIndexes: []collector.PartitionedIndex{
			{SchemaName: "app", RelName: "p", IndexRelName: "pi", IndexRelID: 5,
				IsValid: true, IndexDef: "CREATE INDEX pi ON ONLY app.p USING btree (a)"}},
		Indexes: []collector.IndexStats{{ParentIndexOID: 5, IdxScan: 54, IndexBytes: 5},
			{ParentIndexOID: 5, IdxScan: 8, IndexBytes: 30}, {ParentIndexOID: 17, IdxScan: 101}},
	}
	tc := baseContext(snap, parent, nil, true)
	if tc.LiveTuples != 102 || tc.inserts != 86 || tc.IndexCount != 1 || tc.IndexBytes != 121 ||
		len(tc.Indexes) != 1 || tc.Indexes[0].Scans != 62 || tc.Indexes[0].SizeBytes != 35 ||
		tc.Indexes[0].Definition == "" || !tc.WriteRateKnown {
		t.Fatalf("context: %+v", tc)
	}
	snap.Tables = snap.Tables[:2]
	tc = baseContext(snap, parent, nil, true)
	if tc.writeDays != 0 || tc.WriteRateKnown {
		t.Fatalf("partial child data: %+v", tc)
	}
}
