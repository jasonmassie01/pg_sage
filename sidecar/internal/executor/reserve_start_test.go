package executor

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/config"
)

func TestReservationStopsAtItsOwnerAndRelease(t *testing.T) {
	owner := New(nil, config.DefaultConfig(), time.Time{}, nopLog)
	other := New(nil, config.DefaultConfig(), time.Time{}, nopLog)
	ctx, release, err := owner.ReserveStart(context.Background(), "ANALYZE public.orders")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if owner == other || len(owner.ddlSem) != 1 {
		t.Fatal("slot not acquired")
	}
	borrowed, err := owner.manualSlot(ctx, "ANALYZE public.orders")
	if err != nil {
		t.Fatal(err)
	}
	borrowed()
	if len(owner.ddlSem) != 1 {
		t.Fatal("borrow released the slot")
	}
	free, err := other.manualSlot(ctx, "ANALYZE public.orders")
	if err != nil || len(other.ddlSem) != 1 {
		t.Fatalf("cross-database bypass: %v", err)
	}
	free()
	release()
	free, err = owner.manualSlot(ctx, "ANALYZE public.orders")
	if err != nil || len(owner.ddlSem) != 1 {
		t.Fatalf("stale context still owns slot: %v", err)
	}
	free()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err = owner.ReserveStart(cancelled,
		"ANALYZE public.orders"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
}

func TestConcurrentBuildHoldsForAnOldSnapshot(t *testing.T) {
	pool, ctx := requireDB(t)
	e := New(pool, config.DefaultConfig(), time.Time{}, nopLog)
	e.WithEmergencyStopCheck(func(context.Context) bool { return false })
	e.snapshotAge = 1 * time.Millisecond
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "SELECT pg_catalog.pg_sleep(0.01)"); err != nil {
		t.Fatal(err)
	}
	const build = "CREATE INDEX CONCURRENTLY example ON public.orders (id)"
	for _, sql := range []string{build, "REINDEX INDEX CONCURRENTLY public.example"} {
		err = e.ReadyToStart(ctx, sql)
		if StartHoldCode(err) != "other_work" || !errors.Is(err, ErrOlderSnapshot) {
			t.Fatalf("old snapshot admitted %s: %v", sql, err)
		}
	}
	if err = e.ReadyToStart(ctx, "ANALYZE public.orders"); err != nil {
		t.Fatalf("analysis held: %v", err)
	}
	if err = tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err = e.ReadyToStart(ctx, build); err != nil {
		t.Fatalf("still held after snapshot: %v", err)
	}
}
