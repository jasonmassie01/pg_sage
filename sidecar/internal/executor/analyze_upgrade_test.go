package executor

import (
	"encoding/json"
	"testing"
)

// This comparison has no side effects. The live upgrade engine tests cover
// concurrent producers, PostgreSQL errors, retries and stale relations.
func TestAnalyzeUpgradeRequiresCompleteIdentity(t *testing.T) {
	a := analyzeAdmission{analyzeTarget: analyzeTarget{Database: 10, Relation: 22, Node: 31}}
	old := map[string]any{"analyze_relid": json.Number("22")}
	if !matchesAnalyzeIdentity(nil, a) || !matchesAnalyzeIdentity(old, a) {
		t.Fatal("lost pre-existing single-table compatibility")
	}
	for _, v := range []any{json.Number("22"), uint32(22), float64(22)} {
		d := map[string]any{"analyze_relid": v, "analyze_dbid": uint32(10), "analyze_node": uint32(31)}
		if !matchesAnalyzeIdentity(d, a) {
			t.Fatalf("lost matching evidence: %v", d)
		}
	}
	for _, key := range []string{"analyze_relid", "analyze_dbid", "analyze_node"} {
		invalid := []any{nil, 0, uint32(1), float64(10.5), true, "22", json.Number("4294967296")}
		for _, wrong := range invalid {
			d := map[string]any{"analyze_relid": uint32(22), "analyze_dbid": uint32(10),
				"analyze_node": uint32(31)}
			if wrong == nil {
				delete(d, key)
			} else {
				d[key] = wrong
			}
			if matchesAnalyzeIdentity(d, a) {
				t.Fatalf("wrong or incomplete target accepted: %v", d)
			}
		}
	}
	for _, sql := range []string{"ANALYZE", "ANALYZE public.one, public.two",
		"ANALYZE public.one; ANALYZE public.two"} {
		if got := analyzeRelation(sql); got != "" {
			t.Fatalf("unbound %q accepted as %q", sql, got)
		}
	}
}
