package analyzer

import (
	"context"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/findingcat"
)

// review-rest-06: temp_spill findings resolve only by their own evidence,
// but an evaluated interval must still cover the category for review
// receipts; failing it every cycle left the check unknown forever.
func TestTempSpillCycleCoversReviewReceipt(t *testing.T) {
	now := time.Now()
	prev := &collector.Snapshot{CollectedAt: now.Add(-time.Minute),
		StatsEpoch: now.Add(-time.Hour)}
	cur := &collector.Snapshot{CollectedAt: now, StatsEpoch: now.Add(-time.Hour)}
	a := &Analyzer{eval: newCycleEval(), logFn: noopLog}
	a.eval.evaluated("temp_spill")
	a.finishTempSpillCycle(context.Background(), cur, prev, nil)
	c, ok := findingcat.Lookup("temp_spill")
	if !ok {
		t.Fatal("temp_spill is not a category")
	}
	if got := a.reviewRuleStatus(c, nil); got != "success" {
		t.Fatalf("evaluated temp_spill interval recorded %q", got)
	}
	if a.eval.resolvable(nil)["temp_spill"] {
		t.Fatal("temp spills entered category-wide resolution")
	}
	a.eval = newCycleEval()
	a.eval.fail("temp_spill") // no spill window: the rule could not run
	a.finishTempSpillCycle(context.Background(), cur, prev, nil)
	if got := a.reviewRuleStatus(c, nil); got != "failed" {
		t.Fatalf("unevaluated temp_spill interval recorded %q", got)
	}
}
