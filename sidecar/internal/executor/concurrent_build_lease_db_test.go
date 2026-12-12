package executor

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// v2.6.0 web-e2e-full: approving a CREATE INDEX CONCURRENTLY on a database
// with the default two-connection pool hung. The change lease holds one
// connection for the whole change; the build gate took the other, then
// waited for the build to start, and the build waited for a connection.

// defaultSizePool opens a pool of config.DefaultPGMaxConnections and a
// table to index.
func defaultSizePool(t *testing.T, ctx context.Context) (*pgxpool.Pool, string) {
	t.Helper()
	poolCfg, err := pgxpool.ParseConfig(testdb.SkipUnlessLive(t))
	if err != nil {
		t.Fatalf("parse DSN: %v", err)
	}
	poolCfg.MaxConns = int32(config.DefaultPGMaxConnections)
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		t.Fatalf("open the small pool: %v", err)
	}
	t.Cleanup(pool.Close)
	table := fmt.Sprintf("public.rmnt_lease_%d", time.Now().UnixNano())
	if _, err := pool.Exec(ctx, "CREATE TABLE "+table+" (a int NOT NULL)"+
		"; INSERT INTO "+table+" SELECT g FROM generate_series(1, 200) g"); err != nil {
		t.Fatalf("setup: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), "DROP TABLE IF EXISTS "+table) })
	return pool, table
}

func validIndex(t *testing.T, ctx context.Context, pool *pgxpool.Pool, index string) bool {
	t.Helper()
	var valid bool
	err := pool.QueryRow(ctx, `SELECT indisvalid AND indisready FROM pg_index
		WHERE indexrelid = to_regclass($1)`, index).Scan(&valid)
	if err != nil {
		t.Fatalf("read %s: %v", index, err)
	}
	return valid
}

// With the lease already holding a connection, the build runs ungated on
// the other at once.
func TestBuildBesideALeaseOnTheDefaultPool(t *testing.T) {
	_, ctx := requireDB(t)
	pool, table := defaultSizePool(t, ctx)
	lease, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("hold the lease connection: %v", err)
	}
	defer lease.Release()
	e := New(pool, config.DefaultConfig(), time.Time{}, nopLog)
	e.emergencyStopFn = func(context.Context) bool { return false }

	buildCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	start := time.Now()
	sql := "CREATE INDEX CONCURRENTLY rmnt_lease_ok ON " + table + " (a)"
	if err := e.execConcurrentDDL(buildCtx, sql, nil, WithLockTimeout(3000)); err != nil {
		t.Fatalf("a build beside a held lease failed after %s: %v", time.Since(start), err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("the build took %s: it waited on a gate it could not share", elapsed)
	}
	if !validIndex(t, ctx, pool, "public.rmnt_lease_ok") {
		t.Fatal("rmnt_lease_ok is not valid and ready")
	}
}

// A gate taken before the lease's connection was: the build cannot start
// until the gate lets go after its hold, and then completes.
func TestBuildGateLetsGoOfABuildWaitingForItsConnection(t *testing.T) {
	_, ctx := requireDB(t)
	pool, table := defaultSizePool(t, ctx)
	gate := holdBuildGate(ctx, pool, table)
	if gate == nil {
		t.Fatal("no gate on an idle two-connection pool")
	}
	lease, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("hold the lease connection: %v", err)
	}
	defer lease.Release()
	w := newWatch()
	go w.run(ctx, remnantRun{pool: pool}, gate, 300*time.Millisecond)

	buildCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	start := time.Now()
	sql := "CREATE INDEX CONCURRENTLY rmnt_lease_gated ON " + table + " (a)"
	err = ExecConcurrently(buildCtx, pool, sql, 20*time.Second,
		withBackendPID(w.started), WithLockTimeout(3000))
	w.stop()
	if err != nil {
		t.Fatalf("the build failed after %s: %v", time.Since(start), err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("the build took %s, want about the 300ms hold", elapsed)
	}
	if !validIndex(t, ctx, pool, "public.rmnt_lease_gated") {
		t.Fatal("rmnt_lease_gated is not valid and ready")
	}
}
