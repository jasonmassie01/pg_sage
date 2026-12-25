//go:build integration

package tuner

import (
	"context"

	"github.com/pg-sage/sidecar/internal/analyzer"
)

func (t *Tuner) ContractHint(ctx context.Context, id int64, verdict HintVerdict) analyzer.Finding {
	c := candidate{QueryID: id, Query: "SELECT * FROM public.orders o"}
	return t.buildGatedFinding(ctx, c, nil, "SeqScan(o)", "Plan changed", "Measured comparison",
		&HintComparison{Verdict: verdict, PlainCost: 20, HintedCost: 10})
}

func (t *Tuner) ContractRetirements(ctx context.Context) []analyzer.Finding {
	return t.hintRemovalFindings(ctx)
}

func (t *Tuner) ContractStaleStats() []analyzer.Finding {
	t.staleStatsEmitted = map[string]bool{}
	s := PlanSymptom{Schema: "public", RelationName: "orders", Kind: SymptomStaleStats}
	_, findings := t.extractStaleStats([]PlanSymptom{s, s})
	return findings
}
