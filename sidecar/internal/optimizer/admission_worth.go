package optimizer

import (
	"context"
	"fmt"
	"time"

	"github.com/pg-sage/sidecar/internal/catalogread"
)

const plannerSettingsSQL = `/* pg_sage optimizer */
SELECT current_setting('random_page_cost')::float8,
       current_setting('cpu_tuple_cost')::float8,
       current_setting('cpu_index_tuple_cost')::float8,
       pg_size_bytes(current_setting('shared_buffers'))`

func (o *Optimizer) weigh(ctx context.Context, rec Recommendation, tc TableContext,
	res WhatIfResult) (*Worth, error) {
	keys, include, ok := indexColumns(rec.DDL)
	spec, err := ParseIndexDDL(rec.DDL)
	if err != nil || !ok || len(keys) == 0 {
		return nil, fmt.Errorf("cannot identify index columns")
	}
	columns := append(keyBases(keys), keyBases(include)...)
	var costs plannerCosts
	err = catalogread.New(o.pool, o.catalogTimeouts).QueryRow(ctx, plannerSettingsSQL).Scan(
		&costs.randomPage, &costs.tuple, &costs.indexTuple, &costs.shared)
	if err != nil {
		return nil, fmt.Errorf("read planner prices: %w", err)
	}
	queries := whatIfSample(explainableQueries(tc.Queries), rec.AffectedQueryIDs)
	now := time.Now().UTC()
	rates, hours, err := o.history(ctx, queries, now)
	if err != nil {
		return nil, err
	}
	basis := "whatif"
	if len(res.costs) == 0 && rec.WhatIfReason == "HypoPG unavailable" && hours > 0 {
		if spec.Method != "btree" || spec.Where != "" || spec.Unique {
			return nil, nil
		}
		for _, k := range keys {
			if k.column == "" || k.decor.opclass != "" || k.decor.collation != "" {
				return nil, nil
			}
		}
		basis = "estimate"
		res, err = o.estimate(ctx, tc, keyBases(keys), queries, costs)
		if err != nil {
			return nil, err
		}
	}
	w := scoreReads(queries, res.costs, rates, hours)
	w.Roles = watchRoles(tc.Queries, w.Beneficiaries)
	w.Columns, w.MeasuredAt, w.Basis = columns, now, basis
	w.NotPlanned, w.SizeBytes = res.UnplannedQueryIDs, res.SizeBytes
	w.WriteMsPerDay = -1
	if hours == 24 {
		w.WriteMsPerDay = o.dayPrice(ctx, tc, spec, costs, now.UTC().Truncate(time.Hour))
	} else {
		w.retainObservedBenefits()
	}
	return &w, nil
}

// A reset or a short observation window cannot establish a write price.
// Existing indexes pay for each hot update displaced by the new index.
func (tc TableContext) writePrice(_ []string, spec IndexSpec, c plannerCosts) float64 {
	if tc.writeDays < minimumWriteDays || tc.inserts < 0 || tc.updates < 0 ||
		tc.hot < 0 || tc.hot > tc.updates {
		return -1
	}
	// Lifetime calls do not identify the rows touched in this period.
	// Price every displaced HOT update unless the method preserves HOT.
	displaced := float64(tc.hot) * float64(tc.IndexCount)
	if tc.IsPartitioned {
		displaced = tc.leafHOTEntries
	}
	displaced += float64(tc.hot) // one more entry in the proposed index
	if spec.Method == "brin" && tc.PGMajor >= 16 {
		displaced = 0
	}
	entryMs := .05
	if tc.IndexBytes > 0 && tc.IndexBytes < c.shared {
		entryMs = .005
	}
	entries := float64(tc.inserts) + float64(tc.updates-tc.hot) + displaced
	return entries * entryMs / tc.writeDays
}

func (o *Optimizer) applyWorth(ctx context.Context, r Recommendation, tc TableContext,
	res WhatIfResult) (Recommendation, bool) {
	w, err := o.weigh(ctx, r, tc, res)
	if err != nil {
		o.logFn("WARN", "optimizer: could not price %s: %v", r.Table, err)
		r.WhatIf, r.Validated = WhatIfUnverified, false
		r.WhatIfReason = "Workload history or the current plan is unavailable."
		return r, false
	}
	if w == nil {
		return r, false
	}
	r.Worth = w
	deferPrice := w.WriteMsPerDay < 0 && r.WhatIf == WhatIfVerified
	if w.HoursSeen < 24 && len(w.Beneficiaries) > 0 {
		r.WhatIf, r.Validated = WhatIfUnverified, false
		r.WhatIfReason = fmt.Sprintf("Only %d of 24 hours have observations. "+
			"Estimated savings over those hours are %.0f ms.", w.HoursSeen, w.ObservedSavedMs)
		return withBeneficiaries(r, w), false
	}
	// A missing window belongs at the write-impact gate. Keep the plan
	// evidence for review if this is the only missing input.
	if why := w.Rejection(); why != "" && !(deferPrice && why == unknownWriteCost) {
		// Preserve the measured rejection when the per-statement evidence
		// agrees. Memory and the review packet need the original threshold.
		if r.WhatIf == WhatIfRejected && len(w.Beneficiaries) == 0 && w.HoursSeen >= 24 {
			why = joinReasons(r.WhatIfReason, why)
		}
		r.WhatIf, r.WhatIfReason, r.Validated = WhatIfRejected, why, false
		return r, true
	}
	if w.Basis == "estimate" {
		r.WhatIfReason = "Estimate from a sequential scan. Verify the outcome after approval."
		r.WhatIf, r.Validated = WhatIfUnverified, false
	} else if r.WhatIf == WhatIfRejected {
		// Individual gains can get lost inside a workload-wide average.
		// Keep the original unattended threshold and require review.
		r.WhatIf, r.Validated = WhatIfUnverified, false
		r.WhatIfReason = "Individual statements benefit. Review the workload before applying."
	}
	return withBeneficiaries(r, w), false
}

func withBeneficiaries(r Recommendation, w *Worth) Recommendation {
	r.AffectedQueryIDs = nil
	var best float64
	for _, b := range w.Beneficiaries {
		r.AffectedQueryIDs = append(r.AffectedQueryIDs, b.QueryID)
		best = max(best, min(95, 100*(1-b.CostAfter/b.CostBefore)))
	}
	r.EstimatedImprovementPct = best
	return r
}
