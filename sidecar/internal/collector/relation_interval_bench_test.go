package collector

import (
	"fmt"
	"testing"
	"time"
)

// Isolate just the observer on the gate's 500 and 5,000 table shapes.
// This microbenchmark does not measure SQL, server overhead or client latency.
func BenchmarkRelationObservation(b *testing.B) {
	for _, n := range []int{500, 5000} {
		b.Run(fmt.Sprintf("tables-%d", n), func(b *testing.B) {
			old := &Snapshot{CollectedAt: time.Unix(3600, 0)}
			old.System.RelationStatsEpoch = time.Unix(0, 0)
			for i := range n {
				name := fmt.Sprintf("orders_%d", i)
				old.Tables = append(old.Tables, TableStats{
					SchemaName: "app", RelName: name, RelID: uint32(i + 1)})
				for k := range 3 {
					old.Indexes = append(old.Indexes, IndexStats{
						SchemaName: "app", RelName: name,
						IndexRelName: fmt.Sprintf("%s_key_%d", name, k),
						IndexRelID:   uint32(n + 3*i + k + 1), IsValid: true})
				}
			}
			next := &Snapshot{System: old.System, CollectedAt: old.CollectedAt.Add(time.Hour),
				Tables:  append([]TableStats(nil), old.Tables...),
				Indexes: append([]IndexStats(nil), old.Indexes...)}
			old.ObserveRelations(nil)
			next.Tables[n-1].NTupIns = 15
			b.ReportAllocs()
			for b.Loop() {
				next.ObserveRelations(old)
			}
			got, _, elapsed := next.Tables[n-1].Activity(0)
			if got.NTupIns != 15 || elapsed != time.Hour {
				b.Fatalf("observed %d over %v", got.NTupIns, elapsed)
			}
		})
	}
}
