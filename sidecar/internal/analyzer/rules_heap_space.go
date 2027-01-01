package analyzer

import (
	"fmt"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/custodian/freeze"
	"github.com/pg-sage/sidecar/internal/sre/probes"
)

// ruleHeapSpace identifies possible reusable space from two readings the
// analyzer already has. This is not a measurement or a maintenance plan.
func ruleHeapSpace(cur, _ *collector.Snapshot, cfg *config.Config, extras *RuleExtras) []Finding {
	if cur == nil || cur.StatsReset || cfg == nil || extras == nil || len(extras.FreezeHorizons) == 0 {
		return nil
	}
	threshold := cfg.Analyzer.WraparoundFreezeShare
	if !(threshold > 0 && threshold <= 1) {
		threshold = config.DefaultWraparoundFreezeShare
	}
	tables := make(map[int64]*collector.TableStats, len(cur.Tables))
	for i := range cur.Tables {
		row := &cur.Tables[i]
		tables[int64(row.RelID)] = row
	}
	var findings []Finding
	for _, h := range extras.FreezeHorizons {
		if h.HeapBytes < cfg.Analyzer.BloatPlanMinBytes() || h.Share() >= threshold ||
			!heapSpaceComparable(tables[h.OID], h) {
			continue
		}
		ratio, ok := freeze.EstimatedBloat(h.Pages, h.ExpectedPages)
		if !ok || ratio < freeze.BloatPlanThreshold {
			continue
		}
		ident := h.Schema + "." + h.Table
		findings = append(findings, Finding{
			Category: "heap_space_review", Severity: "info",
			ObjectType: "table", ObjectIdentifier: ident,
			Title: fmt.Sprintf("Heap space estimate for %s: %.0f%% may be unused", ident, ratio*100),
			Detail: map[string]any{"heap_bytes": h.HeapBytes, "bloat_pct": ratio * 100,
				"bloat_source": freeze.BloatSourceEstimate},
			Recommendation: "Catalog estimates can include intentional free space. " +
				"Check fillfactor and whether incoming rows will reuse this space. " +
				"Confirm with pgstattuple_approx if available before planning maintenance.",
		})
	}
	return findings
}

func heapSpaceComparable(t *collector.TableStats, h probes.FreezeHorizon) bool {
	if t == nil || h.OID <= 0 || h.Schema == "" || h.Table == "" || h.Catalog || h.UserCatalog ||
		h.ViaTOAST || wraparoundSkippedSchemas[h.Schema] || h.ExpectedPages == nil || *h.ExpectedPages <= 0 ||
		t.RelPages != h.Pages || t.SchemaName != h.Schema || t.RelName != h.Table ||
		t.NLiveTup <= 0 || t.NDeadTup < 0 || t.ModSinceAnalyze < 0 || t.Restricted {
		return false
	}
	// Substantial churn can make an analyzed row count unrepresentative.
	return t.NDeadTup <= t.NLiveTup/10 && t.ModSinceAnalyze <= t.NLiveTup/10 &&
		h.DeadTupleRatio >= 0 && h.DeadTupleRatio <= 0.1
}
