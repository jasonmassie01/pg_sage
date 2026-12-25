package analyzer

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/collector"
)

// The rule is a pure projection. The executor tests cover live changes to this identity.
func TestAnalyzeProofFindingPinsSnapshotOID(t *testing.T) {
	table := collector.TableStats{
		SchemaName: "public", RelName: "orders", RelID: 4294967295,
		NLiveTup: 10001, ModSinceAnalyze: 10001,
	}
	got := staleTableFinding(table, true, 7)
	if got.Detail["analyze_relid"] != table.RelID ||
		got.RecommendedSQL != `ANALYZE "public"."orders";` || got.ActionRisk != "safe" {
		t.Fatalf("expected exact OID and unchanged recommendation, got %#v", got)
	}
	table.RelID = 0 // retained pre-identity snapshot
	if _, ok := staleTableFinding(table, true, 7).Detail["analyze_relid"]; ok {
		t.Fatal("an unknown OID must not masquerade as measured identity")
	}
}
