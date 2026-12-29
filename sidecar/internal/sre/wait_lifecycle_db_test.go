package sre

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// A bad row is data, not a failure to read the incident stream. The SQL-backed
// source should still deliver the independent cases on each identical poll.
// No shared mutable state in the decoder. Each test owns its malformed rows.
func TestWaitLifecycleTriggerIsolation(t *testing.T) {
	_, pool, ctx := liveStore(t, DefaultLimits())
	src := NewPGTriggerSource(pool, "orders")
	lock := insertIncident(t, ctx, pool, "orders", false, "lock_contention")
	legacy := insertIncident(t, ctx, pool, "orders", false, DetectorSignal(TriggerLWLock))
	plan := insertPlanFinding(t, ctx, pool, "queryid:4711", `{"queryid":4711}`)
	insertAnomalyFinding(t, ctx, pool, "critical", "open", "query_mean_ms:queryid:101",
		anomalyDetail)
	zero := insertWaitRevision(t, ctx, pool, `{}`)
	changed := insertWaitRevision(t, ctx, pool, `{"wait_revision":5}`)
	for _, revision := range []string{`-1`, `"bad"`, `null`, `1.5`, `"3"`, `9223372036854775808`} {
		insertWaitRevision(t, ctx, pool, `{"wait_revision":`+revision+`}`)
	}
	want := map[string]TriggerKind{
		"incident:" + lock: TriggerLock, "incident:" + legacy: TriggerLWLock,
		"incident:" + zero: TriggerLWLock, "incident:" + changed + ":wait:5": TriggerLWLock,
		"finding:" + itoa(plan):                                  TriggerPlan,
		"anomaly:query_mean_ms:queryid:101:2026-11-10T09:00:00Z": TriggerAnomaly,
	}
	for i := 0; i < 2; i++ {
		got, err := src.Triggers(ctx)
		if err != nil || len(got) != len(want) {
			t.Fatalf("wanted %d independent triggers, got %+v, err=%v", len(want), got, err)
		}
		m := byKey(got)
		for key, kind := range want {
			if m[key].Kind != kind {
				t.Errorf("lost %s trigger %q, got %+v", kind, key, got)
			}
		}
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if got, err := src.Triggers(stopped); !errors.Is(err, context.Canceled) || len(got) != 0 {
		t.Fatalf("cancelled query: got %+v, err=%v", got, err)
	}
}

func insertWaitRevision(t *testing.T, ctx context.Context, pool *pgxpool.Pool, row string) string {
	t.Helper()
	id := insertIncident(t, ctx, pool, "orders", false, DetectorSignal(TriggerLWLock))
	_, err := pool.Exec(ctx, `UPDATE sage.incidents SET causal_chain = jsonb_build_array(
		'{"wait_class":"buffer_contention"}'::jsonb || $1::jsonb) WHERE id=$2`, row, id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}
