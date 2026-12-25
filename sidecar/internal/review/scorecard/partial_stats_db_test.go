package scorecard

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

type gateReadPlan struct {
	Rows     float64        `json:"Actual Rows"`
	Loops    float64        `json:"Actual Loops"`
	Rejected float64        `json:"Rows Removed by Join Filter"`
	Plans    []gateReadPlan `json:"Plans"`
}

func (p gateReadPlan) rejectedPairs() float64 {
	total := p.Loops * p.Rejected
	for _, child := range p.Plans {
		total += child.rejectedPairs()
	}
	return total
}

// A bulk import can leave the link table freshly analyzed while plans and
// steps still lack estimates. Reject quadratic work without dictating a join
// algorithm. Use one private transaction to isolate the partial statistics.
func TestGateStepsWithPartialStatistics(t *testing.T) {
	pool, ctx := livePool(t)
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx)
	ids := maxGateSeed(t, ctx, tx)
	slices.Reverse(ids)
	_, err = tx.Exec(ctx, `ANALYZE sage.review_plan;
 SET LOCAL plan_cache_mode=force_custom_plan`)
	require.NoError(t, err)
	read, stop := context.WithTimeout(ctx, 20*time.Second)
	defer stop()
	var stats []struct{ Plan gateReadPlan }
	const profile = "EXPLAIN (ANALYZE, FORMAT JSON, TIMING OFF) "
	err = tx.QueryRow(read, profile+stepsSQL, ids).Scan(&stats)
	require.NoError(t, err)
	require.Len(t, stats, 1)
	plan := stats[0].Plan
	require.Equal(t, float64(20000), plan.Rows)
	// Allow 100 discarded pairs per ID. Scanning the 10,000 IDs for
	// each link discarded 99,990,000 pairs on PostgreSQL 15.
	t.Logf("scorecard joined %.0f rows, rejected %.0f pairs", plan.Rows, plan.rejectedPairs())
	require.Less(t, plan.rejectedPairs(), float64(100*len(ids)))
	steps, err := NewStore(tx).steps(read, append(ids, ids[0], -1))
	require.NoError(t, err)
	require.Len(t, steps, 20000)
	for i, s := range steps {
		if s.RunID != ids[len(ids)-1-i/2] || !s.Accepted || s.Reverted ||
			s.Origin != []string{"model", "generator"}[i%2] || s.Verdict != "improved" {
			t.Fatalf("partial statistics changed step %d: %+v", i, s)
		}
	}
}
