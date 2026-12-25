package tuning

import (
	"fmt"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/collector"
)

// The rate threshold limits index analysis alone. Slow writes still contribute
// to the total, and a table with only HOT updates can still need vacuum.
func TestWriteRatesPreserveColdTables(t *testing.T) {
	prev, cur := writeSnaps(7500, 0, 0, 300, eventsIndexes(0), 100000, 0)
	for _, name := range []string{"slow", "churn"} {
		idx := eventsIndexes(0)
		for i := range idx {
			idx[i].RelName = name
		}
		cur.Indexes = append(cur.Indexes, idx...)
		row := table("public", name, 4000, 1000)
		row.TableBytes = 8 << 20
		prev.Tables = append(prev.Tables, row)
		if name == "slow" {
			row.NTupIns = 2500
		} else {
			row.NTupUpd, row.NTupHotUpd = 7500, 7500
		}
		cur.Tables = append(cur.Tables, row)
	}
	w := ClassifyWorkload(cur, nil, t0)
	got := writeCases(cur, prev, w, nil, DefaultThresholds())
	hot, ok := hasCase(got, "write_amplification:public.events")
	if !ok || len(got) != 2 || hot.Weight < .749999 || hot.Weight > .750001 ||
		!strings.Contains(hot.Reason, "events_kind_idx") {
		t.Fatalf("expected the busy index at 75%% of all writes, got %+v", got)
	}
	churn, ok := hasCase(got, "write_amplification:public.churn")
	if !ok || churn.Weight != 0 || !strings.Contains(churn.Reason, "1000 dead tuples") ||
		strings.Contains(churn.Reason, "index") {
		t.Fatalf("expected churn alone despite unused index, got %+v", churn)
	}
}

// No database or concurrency fixture needed. Both snapshots are immutable.
func BenchmarkColdIndexAnalysis(b *testing.B) {
	prev, cur := writeSnaps(0, 0, 0, 300, eventsIndexes(5), 100000, 0)
	cur.Indexes = append(cur.Indexes, collector.IndexStats{
		SchemaName: "public", RelName: "events", IndexRelName: "events_time",
		IndexDef: "CREATE INDEX events_time ON public.events USING btree (at)",
		IsValid:  true, IdxScan: 3,
	})
	w := ClassifyWorkload(cur, nil, t0)
	th := DefaultThresholds()
	b.ReportAllocs()
	for b.Loop() {
		if cases := writeCases(cur, prev, w, nil, th); len(cases) != 0 {
			b.Fatal(cases)
		}
	}
}

// Zero explicitly asks for all candidates, even tables without writes.
func TestWriteRatesIdleAtZeroThreshold(t *testing.T) {
	prev, cur := writeSnaps(0, 0, 0, 300, eventsIndexes(0), 100000, 0)
	w := ClassifyWorkload(cur, nil, t0)
	th := DefaultThresholds()
	if cs := writeCases(cur, prev, w, nil, th); len(cs) != 0 {
		t.Fatalf("idle at positive threshold: %+v", cs)
	}
	th.MinIndexWritesPerSec = 0
	cs := writeCases(cur, prev, w, nil, th)
	if len(cs) != 1 || cs[0].ID != "write_amplification:public.events" ||
		cs[0].Weight != 0 || !strings.Contains(cs[0].Reason, "events_kind_idx") {
		t.Fatalf("want idle unused index at zero threshold: %+v", cs)
	}
	prev.Tables[0].NTupIns = 1
	if cs := writeCases(cur, prev, w, nil, th); len(cs) != 0 {
		t.Fatalf("reset counters: %+v", cs)
	}
	prev.Tables = nil
	if cs := writeCases(cur, prev, w, nil, th); len(cs) != 0 {
		t.Fatalf("no history: %+v", cs)
	}
}

func BenchmarkSparseWriteCases(b *testing.B) {
	prev, cur := writeSnaps(0, 0, 0, 300, nil, 100000, 0)
	for i := range 5000 {
		name := fmt.Sprintf("logs_%d", i)
		row := table("public", name, 100000, 0)
		prev.Tables = append(prev.Tables, row)
		if i < 10 {
			row.NTupIns = 10000
		}
		cur.Tables = append(cur.Tables, row)
		for _, suffix := range []string{"a", "b", "c"} {
			cur.Indexes = append(cur.Indexes, collector.IndexStats{
				SchemaName: "public", RelName: name, IndexRelName: name + suffix,
				IsValid: true, IsPrimary: suffix == "a", IndexDef: "CREATE INDEX " +
					name + suffix + " ON public." + name + " USING btree (" + suffix + ")",
			})
		}
	}
	w := ClassifyWorkload(cur, nil, t0)
	th := DefaultThresholds()
	b.ReportAllocs()
	for b.Loop() {
		if cs := writeCases(cur, prev, w, nil, th); len(cs) != 10 || cs[0].Weight != 0.1 {
			b.Fatalf("expected 10 equal-weight cases, got %d", len(cs))
		}
	}
}
