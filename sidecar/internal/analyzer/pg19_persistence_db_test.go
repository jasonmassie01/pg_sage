package analyzer

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// Local recording only. One analyzer cycle owns this dispatcher and pool.
func TestPG19ProofAlertAndResolution(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	pool, err := pgxpool.New(ctx, testdb.CreateDatabase(t, "pg19alert"))
	if err != nil {
		t.Fatal("cannot open alert fixture")
	}
	t.Cleanup(pool.Close)
	if err := schema.Bootstrap(ctx, pool); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	d := &alertingDispatcher{}
	a := New(pool, phase2Config(), nil, nil, nil, nil, nil, noopLog)
	a.WithDatabaseName("orders")
	a.WithDispatcher(d)
	const cat = "upgrade_readiness"
	const id = "PostgreSQL 14 to 19 via pg_upgrade: U6"
	f := Finding{Category: cat, ObjectType: "server", ObjectIdentifier: id, Severity: "warning",
		Title: "Upgrade to PostgreSQL 19: Settings (block)", Detail: map[string]any{
			"check": "U6", "status": "block", "source_major": 14, "target_major": 19,
			"reason": "Remove unsupported defaults.", "rows": []any{
				map[string]any{"object": "public.pg_sage_loader()", "source": "routine"}}}}
	for range 2 {
		if err := a.finalizeCycle(ctx, []Finding{f}, map[string]bool{cat: true}); err != nil {
			t.Fatalf("persist: %v", err)
		}
	}
	if n := countFindingRows(t, pool, cat, id, "open"); n != 1 || d.count() != 1 ||
		d.events[0].Type != "finding_opened" || d.events[0].Severity != "warning" {
		t.Fatalf("wanted one open row and local alert across two cycles, rows=%d alerts=%d",
			n, d.count())
	}
	if err := a.finalizeCycle(ctx, nil, map[string]bool{cat: true}); err != nil {
		t.Fatalf("resolution: %v", err)
	}
	if n := countFindingRows(t, pool, cat, id, "resolved"); n != 1 || d.count() != 2 ||
		!d.events[1].Resolve || d.events[1].DedupKey != d.events[0].DedupKey {
		t.Fatalf("wanted one resolved row and matching local event, rows=%d alerts=%d",
			n, d.count())
	}
}
