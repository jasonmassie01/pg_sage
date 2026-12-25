package changeplan

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/snapstore"
	"github.com/pg-sage/sidecar/internal/verify"
)

// The orchestration fixtures inject the general verdict without a collector.
// Supply their positive baseline and after windows separately. The actual
// counter reader is tested against persisted data below, including a veto.
func fixtureDBVerdicts(pool *pgxpool.Pool) VerdictSource {
	return orchestrationVerdicts{pool}
}

type orchestrationVerdicts struct{ pool *pgxpool.Pool }

// Only the measurement clock advances. Engine leases continue to use database time.
func (v orchestrationVerdicts) VerdictForStep(ctx context.Context, s Step, now time.Time) (
	ActionVerdict, error) {
	d := NewDBVerdicts(v.pool)
	if cut := s.Runtime.ExecutedAt; cut != nil && s.Metric != MetricReadback {
		now = cut.Add(min(DefaultOperatorWindow, time.Duration(s.DeadlineMinutes)*time.Minute))
		d.counters = orchestrationCounters{cut: *cut}
	}
	return d.VerdictForStep(ctx, s, now)
}

type orchestrationCounters struct{ cut time.Time }

func (c orchestrationCounters) Window(_ context.Context, ids []int64, from, to time.Time,
	width time.Duration) (verify.CounterWindow, error) {
	blocks := 100.0
	if from.Equal(c.cut) {
		blocks = 50
	}
	result := verify.CounterWindow{Series: verify.Series{}}
	for _, id := range ids {
		for i := range int(to.Sub(from) / width) {
			result.Series[id] = append(result.Series[id], verify.Bucket{
				Calls: 4, TotalMs: 20, Blocks: blocks,
				Start: from.Add(time.Duration(i) * width)})
		}
	}
	return result, nil
}

func TestActualPlanWatchReadsSavedCounters(t *testing.T) {
	f := newEngineFixture(t, "plan_snapshots")
	s := chain(1, 101).Steps[0]
	cut := time.Now().UTC().Truncate(time.Minute).Add(-time.Hour)
	s.Runtime.ExecutedAt = &cut
	seedCounterWindows(t, f.pool, cut)
	got, err := measureTargets(f.ctx, verify.NewCounterSource(f.pool), s, cut.Add(35*time.Minute))
	if err != nil || got.Verdict != "regressed" || got.Detail["targets"] == nil {
		t.Fatalf("saved counters should trip the time guardrail: %+v %v", got, err)
	}
	s.Guardrails = nil
	got, err = measureTargets(f.ctx, verify.NewCounterSource(f.pool), s, cut.Add(35*time.Minute))
	if err != nil || got.Verdict != "improved" {
		t.Fatalf("unguarded blocks: %+v %v", got, err)
	}
}

func seedCounterWindows(t *testing.T, pool *pgxpool.Pool, cut time.Time) {
	t.Helper()
	writer := snapstore.NewWriter()
	var calls, hits, ms int
	epoch := cut.Add(-time.Hour)
	for i := -32; i <= 31; i++ {
		at := cut.Add(time.Duration(i)*time.Minute + 10*time.Second)
		calls += 10
		if i < 0 {
			hits += 100
			ms += 20
		} else {
			hits += 50
			ms += 25
		}
		query, err := json.Marshal([]map[string]any{{"queryid": 101, "query": "SELECT fixture",
			"calls": calls, "rows": calls, "total_exec_time": ms, "shared_blks_hit": hits,
			"shared_blks_read": 0, "temp_blks_written": 0, "temp_blks_read": 0}})
		if err != nil {
			t.Fatal(err)
		}
		system, err := json.Marshal(map[string]any{"active_backends": 1, "statements_epoch": epoch})
		if err != nil {
			t.Fatal(err)
		}
		if err := writer.Persist(context.Background(), pool, at, []snapstore.Row{
			{Category: "queries", Data: query}, {Category: "system", Data: system},
		}); err != nil {
			t.Fatal(err)
		}
	}
}
