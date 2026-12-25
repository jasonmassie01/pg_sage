package asklimit_test

import (
	"github.com/pg-sage/sidecar/internal/agentguard/asklimit"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
	"testing"
)

func TestBoundRequestAndUnboundCallAreSeparate(t *testing.T) {
	t.Parallel()
	ctx := asklimit.Bind(t.Context(), "ava", "mcp:ava")
	if asklimit.Bound(t.Context()) || !asklimit.Bound(ctx) || asklimit.Bound(asklimit.Bind(ctx, "", "")) {
		t.Fatal("invalid attribution")
	}
	if err := asklimit.Reserve(ctx, nil, nil); err == nil {
		t.Fatal("nil pool accepted")
	}
}

func TestCountsPersonalRequestsOnlyForTheirActor(t *testing.T) {
	pool := testdb.PinnedPool(t, testdb.CreateDatabase(t, "ask_cap"))
	ctx := asklimit.Bind(t.Context(), "", "mcp:client")
	if err := schema.Bootstrap(ctx, pool); err != nil {
		t.Fatal(err)
	}
	_, err := pool.Exec(ctx, `INSERT INTO sage.action_queue
 (proposed_by,proposed_via,action_type,action_risk,proposed_sql)
 SELECT 'mcp:client','agent','analyze_table','safe','ANALYZE public.orders'
 FROM generate_series(1,9)`)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	n, err := asklimit.Count(ctx, tx)
	if err != nil || n != 9 {
		t.Fatal(n, err)
	}
	n, err = asklimit.Count(asklimit.Bind(ctx, "", "mcp:else"), tx)
	if err != nil || n != 0 {
		t.Fatal(n, err)
	}
}
