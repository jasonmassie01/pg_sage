package optimizer

import (
	"strings"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
)

// A partitioned relation has no heap. Keep the parent's column statistics
// and logical definitions, but price reads and writes on its leaves.
func (tc *TableContext) addPartitions(snap *collector.Snapshot) {
	tc.Indexes, tc.IndexCount = nil, 0
	attached := map[uint32]IndexInfo{}
	entries := make(map[string]float64, len(tc.PartitionChildren))
	for _, child := range tc.PartitionChildren {
		entries[child] = 0
	}
	seen := seenIndexes{}
	for _, i := range snap.Indexes {
		key := i.SchemaName + "." + i.RelName
		if _, ok := entries[key]; ok && snap.Available("indexes") {
			entries[key] += seen.entries(i)
		}
		if i.ParentIndexOID == 0 {
			continue
		}
		a := attached[i.ParentIndexOID]
		a.Scans += i.IdxScan
		a.SizeBytes += i.IndexBytes
		attached[i.ParentIndexOID] = a
	}
	for _, x := range snap.PartitionedIndexes {
		if x.SchemaName != tc.Schema || x.RelName != tc.Table {
			continue
		}
		a := attached[x.IndexRelID]
		a.Name, a.Definition, a.OID = x.IndexRelName, x.IndexDef, x.IndexRelID
		a.IsUnique, a.IsValid = x.IsUnique, x.IsValid
		tc.Indexes = append(tc.Indexes, a)
		if x.IsValid {
			tc.IndexCount++
		}
	}
	totals, extra, elapsed, ok := tc.leafTotals(snap.Tables, entries)
	if !ok || !snap.Available("partitioned_indexes") {
		tc.WriteRateKnown, tc.writeDays = false, 0
		return
	}
	tc.LiveTuples, tc.DeadTuples = totals.NLiveTup, totals.NDeadTup
	tc.TableBytes, tc.IndexBytes, tc.RelPages = totals.TableBytes, totals.IndexBytes, totals.RelPages
	if elapsed >= 0 {
		tc.setActivity(totals, extra, elapsed)
	}
}

func (tc TableContext) leafTotals(tables []collector.TableStats,
	entries map[string]float64,
) (collector.TableStats, float64, time.Duration, bool) {
	var t collector.TableStats
	var extra float64
	var elapsed time.Duration
	if tc.NestedPartitions || len(tc.PartitionChildren) == 0 {
		return t, 0, 0, false
	}
	want := map[string]bool{}
	for _, child := range tc.PartitionChildren {
		if strings.Count(child, ".") != 1 || want[child] {
			return t, 0, 0, false
		}
		want[child] = true
	}
	for _, x := range tables {
		key := x.SchemaName + "." + x.RelName
		if !want[key] {
			continue
		}
		rows, known := x.Rows()
		if !known || x.Restricted {
			return t, 0, 0, false
		}
		t.NLiveTup += rows
		t.NDeadTup += x.NDeadTup
		t.TableBytes += x.TableBytes
		t.IndexBytes += x.IndexBytes
		t.RelPages += x.RelPages
		x, read, age := x.Activity(entries[key])
		if len(want) == len(tc.PartitionChildren) {
			elapsed = age
		} else if age != elapsed {
			elapsed = -1 // Sizes remain useful even when periods do not match.
		}
		delete(want, key)
		if !addLeafActivity(&t, x) {
			elapsed = -1
		}
		extra += extraIndexWork(x, read)
	}
	return t, extra, elapsed, len(want) == 0
}

// Every observed delta is nonnegative. Check immediately after each leaf
// so overflow cannot be hidden by another addition. Keep the size totals.
func addLeafActivity(t *collector.TableStats, x collector.TableStats) bool {
	t.SeqTupRead += x.SeqTupRead
	t.IdxTupFetch += x.IdxTupFetch
	t.SeqScan += x.SeqScan
	t.IdxScan += x.IdxScan
	t.NTupIns += x.NTupIns
	t.NTupUpd += x.NTupUpd
	t.NTupDel += x.NTupDel
	t.NTupHotUpd += x.NTupHotUpd
	return t.SeqTupRead >= 0 && t.IdxTupFetch >= 0 && t.SeqScan >= 0 && t.IdxScan >= 0 &&
		t.NTupIns >= 0 && t.NTupUpd >= 0 && t.NTupDel >= 0 && t.NTupHotUpd >= 0
}
