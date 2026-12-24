package advisor

import (
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/managedparam"
)

// No shared state. The transform copies each finding, including its detail.
func TestHorizonDBSettingsStayGuidance(t *testing.T) {
	settings := []collector.PGSetting{{Name: "work_mem", Context: "user"}}
	for _, sql := range []string{
		"ALTER SYSTEM SET work_mem = '64MB'",
		"ALTER DATABASE app RESET work_mem",
		"alter\t database app set work_mem = '32MB'",
		"ALTER SYSTEM RESET ALL",
		"ALTER SYSTEM SET work_mem",
		"",
	} {
		f := matrixFinding(sql)
		f.RollbackSQL, f.ActionRisk = "ALTER SYSTEM RESET work_mem", "moderate"
		f.Detail = map[string]any{
			managedparam.DetailKey:          map[string]any{"provider": "azure"},
			analyzer.DetailApprovalRequired: "old", "context": "kept",
		}
		out := TransformForCloud([]analyzer.Finding{f}, " HORIZONDB ", "app", settings)
		if len(out) != 1 {
			t.Fatalf("%q returned %d findings", sql, len(out))
		}
		got := out[0]
		if got.RecommendedSQL != "" || got.RollbackSQL != "" || got.ActionRisk != "" ||
			got.Severity != "info" || got.Detail["context"] != "kept" || len(got.Detail) != 1 {
			t.Errorf("%q retained an action or lost evidence: %+v", sql, got)
		}
		if len(f.Detail) != 3 {
			t.Fatal("mutated input detail")
		}
		assertHorizonGuidance(t, got.Recommendation)
	}
}

func TestHorizonDBGateAndPrompt(t *testing.T) {
	f := gateMatrix(t, matrixFinding("ALTER SYSTEM SET max_wal_size = '4GB'"),
		"horizondb", "app", sighupRows())
	if f.RecommendedSQL != "" || f.RollbackSQL != "" || f.Detail[managedparam.DetailKey] != nil ||
		!strings.Contains(f.Recommendation, "max_wal_size") {
		t.Fatalf("unexpected setting finding: %+v", f)
	}
	assertHorizonGuidance(t, f.Recommendation)
	assertHorizonGuidance(t, platformNote(" HORIZONDB "))
	if out := TransformForCloud(nil, "horizondb", "app"); len(out) != 0 {
		t.Fatal("empty input produced findings")
	}
}

func TestHorizonDBDirectDatabaseSettings(t *testing.T) {
	const index = "CREATE INDEX CONCURRENTLY i ON t (a)"
	in := []analyzer.Finding{
		{RecommendedSQL: "ALTER DATABASE app RESET work_mem"},
		{RecommendedSQL: "ALTER DATABASE app RESET ALL"},
		{RecommendedSQL: index, Category: "missing_index"},
	}
	out := TransformForCloud(in, "horizondb", "app")
	if len(out) != len(in) || out[0].RecommendedSQL != "" || out[1].RecommendedSQL != "" ||
		!strings.Contains(out[0].Recommendation, "work_mem") || out[2].RecommendedSQL != index {
		t.Fatalf("unexpected transformation: %+v", out)
	}
}

func assertHorizonGuidance(t *testing.T, note string) {
	t.Helper()
	for _, want := range []string{"HorizonDB", "guidance-only", "compute pool", "parameter group"} {
		if !strings.Contains(note, want) {
			t.Errorf("missing %q in %q", want, note)
		}
	}
	if strings.Contains(note, "az ") || strings.Contains(note, "flexible-server") {
		t.Errorf("wrong provider command in %q", note)
	}
}
