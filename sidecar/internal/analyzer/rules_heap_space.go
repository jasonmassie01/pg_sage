package analyzer

import (
	"fmt"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/custodian/freeze"
	"github.com/pg-sage/sidecar/internal/sre/probes"
)

func hasHeapSamples(cur, prev *collector.Snapshot) bool {
	return cur != nil && !cur.StatsReset && hasTables(cur, prev)
}

// ruleHeapSpace identifies possible reusable space from two readings the
// analyzer already has. This is not a measurement or a maintenance plan.
func ruleHeapSpace(cur, prev *collector.Snapshot, cfg *config.Config, extras *RuleExtras) []Finding {
	if !hasHeapSamples(cur, prev) || cfg == nil || extras == nil {
		return nil
	}
	threshold := cfg.Analyzer.WraparoundFreezeShare
	if !(threshold > 0 && threshold <= 1) {
		threshold = config.DefaultWraparoundFreezeShare
	}
	floor := cfg.Analyzer.BloatPlanMinBytes()
	horizons := make(map[int64]*probes.FreezeHorizon, len(extras.FreezeHorizons))
	for i := range extras.FreezeHorizons {
		h := &extras.FreezeHorizons[i]
		horizons[h.OID] = h
	}
	var findings []Finding
	for i := range cur.Tables {
		row := &cur.Tables[i]
		h := horizons[int64(row.RelID)]
		if h == nil && row.TableBytes > 0 && row.TableBytes < floor {
			continue
		}
		ident := row.SchemaName + "." + row.RelName
		if h != nil && h.Schema == row.SchemaName && h.Table == row.RelName {
			delete(horizons, h.OID)
			if h.HeapBytes > 0 && h.HeapBytes < floor && row.TableBytes > 0 && row.TableBytes < floor {
				continue
			}
		}
		if h == nil || h.Share() >= threshold || !heapSpaceComparable(row, *h) {
			extras.holdOpen("heap_space_review", ident)
			continue
		}
		ratio, ok := freeze.EstimatedBloat(h.Pages, h.ExpectedPages)
		if !ok || h.HeapBytes <= 0 {
			extras.holdOpen("heap_space_review", ident)
			continue
		}
		if h.HeapBytes >= floor && ratio >= freeze.BloatPlanThreshold {
			findings = append(findings, heapSpaceFinding(ident, h.HeapBytes, ratio))
		}
	}
	// A large relation can drop out of this cycle's table sample while the
	// independent horizon reader still sees it. No matched row means no verdict.
	for _, h := range horizons {
		if h.HeapBytes >= floor {
			extras.holdOpen("heap_space_review", h.Schema+"."+h.Table)
		}
	}
	return findings
}

func heapSpaceFinding(ident string, size int64, ratio float64) Finding {
	return Finding{
		Category: "heap_space_review", Severity: "info",
		ObjectType: "table", ObjectIdentifier: ident,
		Title: fmt.Sprintf("Heap space estimate for %s: %.0f%% may be unused", ident, ratio*100),
		Detail: map[string]any{"heap_bytes": size, "bloat_pct": ratio * 100,
			"bloat_source": freeze.BloatSourceEstimate},
		Recommendation: "Catalog estimates can include intentional free space. " +
			"Check fillfactor and whether incoming rows will reuse this space. " +
			"Confirm with pgstattuple_approx if available before planning maintenance.",
	}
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
