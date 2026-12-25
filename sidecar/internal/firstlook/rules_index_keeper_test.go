package firstlook

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/collector"
)

// CHG-04 Do 5: First look and the analyzer name the same copy to drop. No
// concurrent-access tests: both rules are pure functions of their input.

type copySpec struct {
	name            string
	oid             uint32
	unique, primary bool
	parent          uint32
	scans           int64
}

func analyzerVictims(specs []copySpec) map[string]analyzer.Finding {
	snap := &collector.Snapshot{}
	for _, s := range specs {
		def := "CREATE INDEX "
		if s.unique || s.primary {
			def = "CREATE UNIQUE INDEX "
		}
		snap.Indexes = append(snap.Indexes, collector.IndexStats{SchemaName: "public",
			RelName: "orders", IndexRelName: s.name, IsValid: true, IdxScan: s.scans,
			IsUnique: s.unique || s.primary, IsPrimary: s.primary, IndexRelID: s.oid,
			ParentIndexOID: s.parent,
			IndexDef:       def + s.name + " ON public.orders USING btree (status)"})
	}
	out := map[string]analyzer.Finding{}
	for _, rule := range analyzer.AllRules {
		if rule.Name != "duplicate_indexes" {
			continue
		}
		for _, f := range rule.Fn(snap, nil, nil, nil) {
			out[f.ObjectIdentifier] = f
		}
	}
	return out
}

func firstLookVictims(specs []copySpec) map[string]bool {
	var idx []Index
	for _, s := range specs {
		idx = append(idx, Index{OID: s.oid, TableOID: 1, Schema: "public",
			Table: "orders", Name: s.name, Columns: []int16{3}, KeyColumns: 1,
			OpClasses: []uint32{3126}, Collations: []uint32{100}, AccessMethod: "btree",
			Unique: s.unique || s.primary, Primary: s.primary, ConstraintBacked: s.primary,
			Valid: true, Ready: true, Scans: s.scans, ParentOID: s.parent,
			IsPartition: s.parent != 0})
	}
	out := map[string]bool{}
	items, _ := DuplicateIndexes(idx)
	for _, it := range items {
		out[it.Object] = true
	}
	return out
}

func TestDuplicateKeeper_AnalyzerAgreesWithFirstLook(t *testing.T) {
	cases := []struct {
		name  string
		specs []copySpec
		drop  []string // the victims
		keep  string
	}{
		{"fresh pair", []copySpec{{name: "a", oid: 10}, {name: "b", oid: 11}},
			[]string{"public.b"}, "public.a"},
		{"listed the other way", []copySpec{{name: "b", oid: 11}, {name: "a", oid: 10}},
			[]string{"public.b"}, "public.a"},
		{"the newer one is used more", []copySpec{{name: "a", oid: 10},
			{name: "b", oid: 11, scans: 5000}}, []string{"public.b"}, "public.a"},
		{"three copies name one keeper", []copySpec{{name: "c", oid: 12},
			{name: "a", oid: 10}, {name: "b", oid: 11}},
			[]string{"public.b", "public.c"}, "public.a"},
		{"a newer unique one stays", []copySpec{{name: "a", oid: 10}, {name: "c", oid: 11},
			{name: "u", oid: 12, unique: true}},
			[]string{"public.a", "public.c"}, "public.u"},
		{"the primary key stays", []copySpec{{name: "a", oid: 10},
			{name: "p", oid: 12, primary: true}}, []string{"public.a"}, "public.p"},
		{"an attached one stays", []copySpec{{name: "a", oid: 10},
			{name: "part", oid: 12, parent: 9}}, []string{"public.a"}, "public.part"},
		{"a unique one never goes for a plain one", []copySpec{
			{name: "u", oid: 10, unique: true}, {name: "part", oid: 12, parent: 9}}, nil, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			found, look := analyzerVictims(c.specs), firstLookVictims(c.specs)
			if len(found) != len(c.drop) || len(look) != len(c.drop) {
				t.Fatalf("analyzer drops %v, First look %v, want %v", found, look, c.drop)
			}
			for _, victim := range c.drop {
				f, ok := found[victim]
				if !ok || !look[victim] {
					t.Fatalf("%s: analyzer %t, First look %t", victim, ok, look[victim])
				}
				if f.Detail["keep_index"] != c.keep {
					t.Fatalf("%s keeps %v, want %s", victim, f.Detail["keep_index"], c.keep)
				}
			}
		})
	}
}

// The kept copy's OID travels with the proposal.
func TestDuplicateKeeper_StoresTheOID(t *testing.T) {
	f := analyzerVictims([]copySpec{{name: "a", oid: 10}, {name: "b", oid: 11}})["public.b"]
	if f.Detail["keep_index_oid"] != int64(10) {
		t.Fatalf("keep_index_oid = %v, want 10", f.Detail["keep_index_oid"])
	}
}
