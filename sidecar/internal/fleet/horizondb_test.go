package fleet

import (
	"strings"
	"testing"
)

// No shared state. A nil pool cannot supply live extension evidence.
func TestHorizonDBReadiness(t *testing.T) {
	caps := CollectProviderCapabilities(t.Context(), nil, " HORIZONDB ", executeAnalyze)
	if caps.Provider != "horizondb" || caps.LogAccess != "unavailable" ||
		caps.ReadyForAutoSafe || len(caps.ActionFamilies) == 0 {
		t.Fatalf("unexpected HorizonDB capabilities: %+v", caps)
	}
	for _, family := range caps.ActionFamilies {
		if family.Supported || family.BlockedReason == "" {
			t.Errorf("unexpected HorizonDB action: %+v", family)
		}
	}
	assertLimitation(t, caps.Limitations, "guidance-only")
	assertLimitation(t, caps.Limitations, "azure.extensions")
	notes := strings.Join(caps.Limitations, " ")
	if strings.Contains(notes, "az ") || strings.Contains(notes, "Azure Monitor") {
		t.Errorf("unexpected control plane: %s", notes)
	}
	const ext = "pg_stat_statements"
	if caps.ExtensionHints[ext] != "azure_extensions_allowlist_required" ||
		caps.Extensions[ext] != "unknown" {
		t.Errorf("missing or overstated %s readiness: %v / %v",
			ext, caps.ExtensionHints, caps.Extensions)
	}
}
