package analyzer

import (
	"fmt"
	"strings"

	"github.com/pg-sage/sidecar/internal/optimizer"
)

// OptimizerRecommendationFinding maps one admitted index candidate to a
// finding. Its evidence is the HypoPG what-if (addWhatIfDetail); it carries
// no plan_source since the optimizer stopped capturing plans
// (indexes-05). Identity is
// "schema.table|<normalized index definition>" with the fixed optimizer
// category, so several candidates for one table
// persist independently and the optimizer's open-finding lookup matches
// exactly what is emitted (C05, C06, G2-B19, G3-B13). The table is kept
// separately in Detail["table"]; use OptimizerFindingTable to read it.
func OptimizerRecommendationFinding(rec optimizer.Recommendation) Finding {
	indexCategory := rec.IndexCategory
	if indexCategory == "" {
		indexCategory = rec.Category
	}
	ident := rec.FindingIdentifier()
	detail := map[string]any{
		"table":                     rec.Table,
		"index_fingerprint":         strings.TrimPrefix(ident, rec.Table+"|"),
		"ddl":                       rec.DDL,
		"drop_ddl":                  rec.DropDDL,
		"llm_rationale":             rec.Rationale,
		"action_risk":               optimizer.RiskTierForRecommendation(rec),
		"index_type":                rec.IndexType,
		"category":                  optimizer.OptimizerCategory,
		"index_category":            indexCategory,
		"estimated_improvement_pct": rec.EstimatedImprovementPct,
		"hypopg_validated":          rec.Validated,
		"affected_queries":          rec.AffectedQueries,
		"queryids":                  rec.AffectedQueryIDs,
	}
	f := Finding{
		Category:         optimizer.OptimizerCategory,
		Severity:         rec.Severity,
		ObjectType:       "index",
		ObjectIdentifier: ident,
		Title:            fmt.Sprintf("Index recommendation for %s", rec.Table),
		Detail:           detail,
		Recommendation:   rec.Rationale,
		RecommendedSQL:   rec.DDL,
		RollbackSQL:      rec.DropDDL,
		ActionRisk:       optimizer.RiskTierForRecommendation(rec),
	}
	addWhatIfDetail(&f, rec)
	if w := rec.Worth; w != nil {
		detail["worth"], detail["columns"] = w, w.Columns
		if w.HoursSeen >= 24 {
			detail["saved_ms_per_day"] = w.SavedMsPerDay
		}
		f.Recommendation += fmt.Sprintf(" Based on %d complete hours of workload history.",
			w.HoursSeen)
		if w.Basis == "estimate" || w.HoursSeen < 24 {
			detail[DetailApprovalRequired] = "Review the estimated benefit before building."
		}
	}
	if rec.PartitionedParent {
		advisePartitionPlan(&f, rec)
	}
	return f
}

// addWhatIfDetail records the HypoPG evidence and the verdict the executor
// gates on: only a "verified" index may run without approval (Phase 0
// item 7).
func addWhatIfDetail(f *Finding, rec optimizer.Recommendation) {
	if rec.CostEstimate != nil && rec.CostEstimate.EstimatedSizeBytes > 0 {
		f.Detail["estimated_size_bytes"] = rec.CostEstimate.EstimatedSizeBytes
	}
	verdict := rec.WhatIf
	if verdict == "" {
		verdict = optimizer.WhatIfUnverified
	}
	f.Detail["what_if_verdict"] = verdict
	if rec.WhatIfReason != "" {
		f.Detail["what_if_reason"] = rec.WhatIfReason
	}
	// A partial measurement's evidence (indexes-06): how many statements
	// were planned, and which could not be.
	if rec.WhatIfMeasured > 0 || len(rec.WhatIfUnplannedQueryIDs) > 0 {
		f.Detail["what_if_measured"] = rec.WhatIfMeasured
	}
	if len(rec.WhatIfUnplannedQueryIDs) > 0 {
		f.Detail["what_if_unplanned_queryids"] = rec.WhatIfUnplannedQueryIDs
	}
}

// advisePartitionPlan makes an index on a partitioned table advisory:
// PostgreSQL rejects CREATE INDEX CONCURRENTLY on the parent, so there is
// no single executable statement; the plan is in the detail.
func advisePartitionPlan(f *Finding, rec optimizer.Recommendation) {
	f.RecommendedSQL, f.RollbackSQL = "", ""
	f.Detail["partitioned_parent"] = true
	note := "This table is partitioned, so the index cannot be built " +
		"CONCURRENTLY on the parent. "
	if len(rec.PartitionPlan) > 0 {
		f.Detail["partition_plan"] = rec.PartitionPlan
		note += "Run partition_plan in order: the parent index ON ONLY, then each " +
			"partition's index CONCURRENTLY and ATTACH PARTITION."
	} else {
		note += "It has sub-partitioned partitions: build the index per leaf " +
			"partition and attach each level."
	}
	f.Recommendation = strings.TrimSpace(rec.Rationale + "\n\n" + note)
}

// OptimizerFindingTable returns the "schema.table" an optimizer finding
// targets: Detail["table"] when present, otherwise the identifier prefix
// before '|' (legacy findings used the bare table as identifier).
func OptimizerFindingTable(f Finding) string {
	if t, ok := f.Detail["table"].(string); ok && t != "" {
		return t
	}
	table, _, _ := strings.Cut(f.ObjectIdentifier, "|")
	return table
}
