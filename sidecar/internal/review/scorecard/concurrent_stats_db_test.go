package scorecard

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// A concurrent ANALYZE sees the pages filled by a bulk import but not the
// uncommitted rows. With near-zero estimates a join can repeatedly scan
// 10,000 plans for each of 20,000 steps. Exercise this before autoanalyze
// repairs the estimates. The importing transaction reads its own rows.
func TestGateStepsDuringConcurrentAnalyze(t *testing.T) {
	pool, ctx := livePool(t)
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx)
	ids := maxGateSeed(t, ctx, tx)
	slices.Reverse(ids)

	// Use a different session while the import is still invisible to it.
	for _, sql := range []string{
		"ANALYZE sage.review_plan", "ANALYZE sage.plan",
		"ANALYZE sage.plan_step", "ANALYZE sage.plan_step_origin",
	} {
		_, err = pool.Exec(ctx, sql)
		require.NoError(t, err)
	}
	_, err = tx.Exec(ctx, "SET LOCAL plan_cache_mode = force_custom_plan")
	require.NoError(t, err)

	read, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	const profile = "EXPLAIN (ANALYZE, FORMAT JSON, TIMING OFF) "
	var stats []struct{ Plan gateReadPlan }
	err = tx.QueryRow(read, profile+stepsSQL, ids).Scan(&stats)
	require.NoError(t, err)
	require.Len(t, stats, 1)
	plan := stats[0].Plan
	require.Equal(t, float64(20000), plan.Rows)
	t.Logf("concurrent statistics joined %.0f rows, rejected %.0f pairs",
		plan.Rows, plan.rejectedPairs())
	require.Less(t, plan.rejectedPairs(), float64(100*len(ids)))

	steps, err := NewStore(tx).steps(read, ids)
	require.NoError(t, err)
	require.Len(t, steps, 20000)
	for i, step := range steps {
		if step.RunID != ids[len(ids)-1-i/2] || step.Origin != []string{"model", "generator"}[i%2] ||
			!step.Accepted || step.Reverted || step.Verdict != "improved" {
			t.Fatalf("concurrent statistics changed step %d: %+v", i, step)
		}
	}
}
