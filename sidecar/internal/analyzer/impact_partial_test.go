package analyzer_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/optimizer"
)

// This projection is pure. A caller can supply an older rate estimate
// computed from partial history. It must not influence daily priorities.
func TestImpactIntervalFindingBenefit(t *testing.T) {
	for _, hours := range []int{0, 1, 23, 24} {
		t.Run(strconv.Itoa(hours)+"_hours", func(t *testing.T) {
			t.Parallel()
			w := &optimizer.Worth{HoursSeen: hours, Basis: "whatif", SavedMsPerDay: 144000,
				SizeBytes: 8192, Columns: []string{"customer_id"}}
			rec := optimizer.Recommendation{
				Table: "public.orders", WhatIfMeasured: 1, IndexType: "btree",
				DDL: "CREATE INDEX CONCURRENTLY orders_c ON public.orders(customer_id)", Worth: w,
			}
			f := analyzer.OptimizerRecommendationFinding(rec)
			daily, present := f.Detail["saved_ms_per_day"]
			if present != (hours == 24) || present && daily != 144000.0 ||
				f.Detail["worth"] != w || f.Detail["what_if_measured"] != 1 ||
				!strings.Contains(f.Recommendation, "hour") {
				t.Errorf("%d hours lost evidence or promoted a projection: %v", hours, f.Detail)
			}
		})
	}
}
