package analyzer

import (
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/catalogfacts"
	"github.com/pg-sage/sidecar/internal/collector"
)

// Use live facts so definition parsing and its cache do not affect allocations.
func fkLookupCatalog(n int) *collector.Snapshot {
	s := &collector.Snapshot{
		Tables:  make([]collector.TableStats, 0, n),
		Indexes: make([]collector.IndexStats, 0, 3*n),
	}
	for i := range n {
		table := fmt.Sprintf("t_%04d", i)
		oid := uint32(100 + n + i)
		s.Tables = append(s.Tables, collector.TableStats{
			SchemaName: "app", RelName: table, Relkind: "r", RelID: oid, NLiveTup: 20000,
		})
		for j, col := range []string{"id", "tenant_id", "created_at"} {
			name := table + "_" + col
			s.Indexes = append(s.Indexes, collector.IndexStats{
				DatabaseOID: 10, TableOID: oid, IndexRelID: uint32(100 + 2*n + i*3 + j),
				SchemaName: "app", RelName: table, IndexRelName: name,
				IsPrimary: j == 0, IsUnique: j == 0, IsValid: true, IndexBytes: 12 << 20,
				Facts:    &catalogfacts.Index{AM: "btree", Keys: 1, Names: []string{col}},
				IndexDef: "CREATE INDEX " + name + " ON app." + table + " (" + col + ")",
			})
		}
	}
	return s
}

// One child per parent makes building the FK tree visible independently of
// grouping indexes. All tables are logged so the unlogged set stays empty.
func fkLookupPartitions(tables []collector.TableStats) *collector.Snapshot {
	s := &collector.Snapshot{Tables: append([]collector.TableStats(nil), tables...)}
	for _, leaf := range tables {
		parent := leaf.RelName + "_parent"
		s.Tables = append(s.Tables, collector.TableStats{
			SchemaName: "app", RelName: parent, Relkind: "p",
		})
		s.Partitions = append(s.Partitions, collector.PartitionInfo{
			ParentSchema: "app", ParentTable: parent, ChildSchema: "app", ChildTable: leaf.RelName,
		})
	}
	return s
}

// AllocsPerRun measures the process. Keep this serial and compare a local
// control with fixed headroom for race instrumentation and runner noise.
func TestFKLookupNoKeysAllocations(t *testing.T) {
	indexed := fkLookupCatalog(256)
	trees := fkLookupPartitions(indexed.Tables)
	cfg, extra := unusedCfg(), &RuleExtras{}
	for _, keys := range [][]collector.ForeignKey{nil, {}} {
		for _, tc := range []struct {
			name string
			snap *collector.Snapshot
		}{
			{"indexes", indexed},
			{"partitions", trees},
		} {
			tc.snap.ForeignKeys = keys
			base := &collector.Snapshot{Tables: tc.snap.Tables, ForeignKeys: keys}
			check := func(rule string, run func(*collector.Snapshot)) {
				t.Helper()
				before := testing.AllocsPerRun(8, func() { run(base) })
				after := testing.AllocsPerRun(8, func() { run(tc.snap) })
				if after > before+16 {
					t.Errorf("%s %s nilKeys=%t: allocations %.0f -> %.0f, want growth <= 16",
						rule, tc.name, keys == nil, before, after)
				}
			}
			check("missing", func(s *collector.Snapshot) {
				if got := ruleMissingFKIndexes(s, nil, nil, nil); got != nil {
					t.Fatalf("no keys: expected nil, got %+v", got)
				}
			})
			check("unused", func(s *collector.Snapshot) {
				runtime.KeepAlive(newUnusedEval(s, nil, cfg, extra))
			})
		}
	}
}

// A failed read must still hold both categories before the rules can run.
func TestFKLookupUnavailable(t *testing.T) {
	s := fkLookupCatalog(1)
	a := &Analyzer{eval: newCycleEval()}
	for _, r := range AllRules {
		if r.Name == "unused_indexes" || r.Name == "missing_fk_indexes" {
			if a.holdMissingEvidence(r, s) {
				t.Fatalf("%s held on a successful empty read", r.Name)
			}
			s.Unavailable = map[string]string{"foreign_keys": "statement timeout"}
			if !a.holdMissingEvidence(r, s) || r.Needs(s, nil) {
				t.Fatalf("%s accepted missing key evidence", r.Name)
			}
			s.Unavailable = nil
		}
	}
	if !a.eval.hasFailed("unused_index") || !a.eval.hasFailed("missing_fk_index") {
		t.Fatal("missing key evidence allowed clearance")
	}
}

func TestFKLookupEmptyResetAndIdentity(t *testing.T) {
	s := fkLookupCatalog(1)
	s.Indexes = s.Indexes[1:2]
	idx := &s.Indexes[0]
	reset := resetT
	idx.StatsReset = &reset
	s.Unavailable = map[string]string{"replication": "timeout"}
	now := reset.Add(7*day - time.Microsecond)
	id := idx.SchemaName + "." + idx.IndexRelName
	extra := &RuleExtras{Now: func() time.Time { return now },
		FirstSeen: map[string]time.Time{id: reset.Add(-10 * day)}}
	run := func() []Finding { return ruleUnusedIndexes(s, nil, unusedCfg(), extra) }
	if got := run(); len(got) != 0 || !extra.FirstSeen[id].Equal(reset) {
		t.Fatalf("before window: findings=%+v first seen=%v", got, extra.FirstSeen[id])
	}
	now = reset.Add(7 * day)
	got := run()
	if len(got) != 1 || got[0].ObjectIdentifier != id || got[0].Category != "unused_index" {
		t.Fatalf("at window: want %s, got %+v", id, got)
	}
	d := got[0].Detail
	if d["drop_index_oid"] != int64(idx.IndexRelID) || d["table_oid"] != int64(idx.TableOID) ||
		d["database_oid"] != int64(idx.DatabaseOID) || d["replica_index_usage"] != "unknown" ||
		d["unused_since"] != reset.Format(time.RFC3339) || d[DetailApprovalRequired] == nil {
		t.Fatalf("wrong identity, window or standby gate: %+v", d)
	}
	idx.IndexRelID++
	if got := run(); len(got) != 0 || !extra.FirstSeen[id].Equal(now) {
		t.Fatalf("new object reused prior evidence: %+v", got)
	}
}

// Both rules are in-memory snapshot consumers. No DB or shared mutable state.
func TestFKLookupPartitionTransitions(t *testing.T) {
	s := partitionedEvents()
	id := "app.events_p0_cust"
	extra := &RuleExtras{Now: func() time.Time { return resetT },
		FirstSeen: map[string]time.Time{id: resetT.Add(-10 * day)}}
	run := func() []Finding { return ruleUnusedIndexes(s, nil, unusedCfg(), extra) }
	got := ruleMissingFKIndexes(s, nil, nil, nil)
	if len(got) != 1 || got[0].ObjectIdentifier != "app.events_p1a(customer_id)" ||
		got[0].Detail["partition_of"] != "app.events" {
		t.Fatalf("want only the uncovered leaf, got %+v", got)
	}
	if drops := run(); len(drops) != 0 {
		t.Fatalf("sole supporting index exposed: %+v", drops)
	}
	s.ForeignKeys[0].Schema = ""
	if got := ruleMissingFKIndexes(s, nil, nil, nil); len(got) != 0 {
		t.Fatalf("guessed an unknown schema: %+v", got)
	}
	if drops := run(); len(drops) != 0 {
		t.Fatalf("unknown schema lost leaf protection: %+v", drops)
	}
	s.Indexes = append(s.Indexes, collector.IndexStats{
		SchemaName: "app", RelName: "events_p0", IndexRelName: "alt", IdxScan: 1, IsValid: true,
		IndexDef: "CREATE INDEX alt ON app.events_p0 USING btree (customer_id, created_at)",
	})
	if drops := run(); len(drops) != 1 || drops[0].ObjectIdentifier != id {
		t.Fatalf("alternate leaf support not recognized: %+v", drops)
	}
}

func BenchmarkFKLookup(b *testing.B) {
	s := fkLookupCatalog(5000)
	cfg, extra := unusedCfg(), &RuleExtras{}
	for _, name := range []string{"empty", "one"} {
		if name == "one" {
			s.ForeignKeys = []collector.ForeignKey{{
				Schema: "app", TableName: s.Tables[0].RelName, Columns: []string{"tenant_id"},
				RefSchema: "app", ReferencedTable: "tenants", ConstraintName: "tenant_fk",
			}}
		}
		b.Run(name+"/missing", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				ruleMissingFKIndexes(s, nil, nil, nil)
			}
		})
		b.Run(name+"/unused", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				newUnusedEval(s, nil, cfg, extra)
			}
		})
	}
}
