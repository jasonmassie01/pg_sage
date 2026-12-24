package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/testdb"
)

// The live lock chain must stay active until cancellation, even during slow token checks.
func TestM5ActiveChainFollowsFixtureContext(t *testing.T) {
	t.Parallel()
	dsn := testdb.CreateDatabase(t, "mcp_holder")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	pool := openComposedPool(t, ctx, dsn)
	ch := startM5ActiveChain(t, ctx, dsn, pool)
	assertM5HolderActive(t, pool, ch)
	cancel()
	select {
	case err := <-ch.done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("holder finished with %v, want fixture cancellation", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("fixture cancellation left the holder running")
	}
}

func assertM5HolderActive(t *testing.T, pool *pgxpool.Pool, ch *m5Chain) {
	t.Helper()
	var blocked bool
	err := pool.QueryRow(t.Context(), `SELECT EXISTS (
		SELECT 1 FROM pg_catalog.pg_stat_activity
		WHERE datname = current_database() AND state = 'active'
		  AND $1 = ANY(pg_catalog.pg_blocking_pids(pid))
	)`, ch.holderPID).Scan(&blocked)
	if err != nil || !blocked {
		t.Fatalf("holder PID %d no longer blocks a live waiter: %v", ch.holderPID, err)
	}
}
