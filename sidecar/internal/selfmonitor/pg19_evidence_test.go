package selfmonitor

import (
	"maps"
	"testing"
)

// Pure classification. Preserve explicit workload filters and original evidence.
func TestPG19ProofOnlyCatalogEvidenceIsExempt(t *testing.T) {
	t.Parallel()
	detail := map[string]any{"check": "U6", "status": "block", "source_major": 18,
		"target_major": 19, "reason": "pg_sage checked local defaults.",
		"rows": []any{map[string]any{"object": "public.pg_sage_ingest()"}}}
	f := FindingFields{Category: "upgrade_readiness", ObjectType: "server",
		ObjectIdentifier: "PostgreSQL 18 to 19 via pg_upgrade: U6",
		Title:            "Upgrade to PostgreSQL 19: Settings (block)", Detail: detail}
	if IsFinding(f) || detail["reason"] == nil || detail["rows"] == nil {
		t.Error("structured evidence was filtered or changed")
	}
	for _, mutate := range []func(*FindingFields){
		func(f *FindingFields) { f.Category = "slow_query" },
		func(f *FindingFields) { f.ObjectIdentifier = "sage.findings" },
		func(f *FindingFields) { f.Title = "pg_sage footprint" },
		func(f *FindingFields) { f.RecommendedSQL = "SELECT * FROM sage.findings" },
		func(f *FindingFields) { f.Detail["query_text"] = "SELECT 1 FROM sage.findings" },
		func(f *FindingFields) { f.Detail["other"] = "/* pg_sage */" },
	} {
		suspect := f
		suspect.Detail = maps.Clone(detail)
		mutate(&suspect)
		if !IsFinding(suspect) {
			t.Errorf("explicit self evidence was lost: %+v", suspect)
		}
	}
}
