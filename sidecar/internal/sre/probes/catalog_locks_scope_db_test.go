package probes

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/testdb"
)

// foreignRoleWait has a session of another database alter a fresh role in
// an open transaction (a row of the shared pg_authid) and a session of
// this database alter it too, so it waits on the foreign session. It
// returns both pids; the sessions end and the role is dropped at cleanup.
func foreignRoleWait(t *testing.T, ctx context.Context, pool *pgxpool.Pool) (waiter,
	foreign int) {
	t.Helper()
	otherDSN := testdb.CreateDatabase(t, "sre_scope_foreign")
	role := pgx.Identifier{fmt.Sprintf("sre_scope_role_%d_%d", os.Getpid(),
		time.Now().UnixNano()%100000)}.Sanitize()
	if _, err := pool.Exec(ctx, "CREATE ROLE "+role+" NOLOGIN"); err != nil {
		t.Fatalf("create role: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), "DROP ROLE IF EXISTS "+role) })
	holder := dialLive(t, ctx, otherDSN)
	t.Cleanup(func() { _ = holder.Close(context.Background()) })
	for _, sql := range []string{"BEGIN", "ALTER ROLE " + role + " CONNECTION LIMIT 1"} {
		if _, err := holder.Exec(ctx, sql); err != nil {
			t.Fatalf("foreign %s: %v", sql, err)
		}
	}
	_ = holder.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&foreign)
	w := dialLive(t, ctx, testdb.SkipUnlessLive(t))
	_ = w.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&waiter)
	wctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = w.Exec(wctx, "ALTER ROLE "+role+" CONNECTION LIMIT 2")
	}()
	t.Cleanup(func() { cancel(); <-done; _ = w.Close(context.Background()) })
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var blockers []int
		_ = pool.QueryRow(ctx, "SELECT pg_blocking_pids($1)", waiter).Scan(&blockers)
		if slices.Contains(blockers, foreign) {
			return waiter, foreign
		}
		if time.Now().After(deadline) {
			t.Fatalf("waiter %d is not blocked by the foreign session %d", waiter, foreign)
		}
	}
}

// Fleet isolation of the database-scoped lock_graph (its blocker join
// reads the activity's database oid): a blocker of another database is
// denied evidence, never an edge carrying its pid, while the cluster
// scope shows the same edge with that session.
func TestLockGraph_DatabaseScopeDeniesABlockerOfAnotherDatabase(t *testing.T) {
	pool, ctx := livePool(t)
	waiter, foreign := foreignRoleWait(t, ctx, pool)
	edges, err := LockEdges(NewRunner(pool, Catalog(), NewLimiter(1)).Run(ctx, LockGraph,
		Args{}))
	if err != nil || !slices.ContainsFunc(edges, func(e LockEdge) bool {
		return e.WaiterPID == waiter && e.BlockerPID == foreign && e.BlockerKind == "backend"
	}) {
		t.Fatalf("cluster lock_graph lacks %d <- foreign %d: %+v (%v)", waiter, foreign,
			edges, err)
	}
	policy := databasePolicy(pool.Config().ConnConfig.Database)
	policy.Binding = PoolBinding(pool)
	res := NewRunner(pool, Catalog(), nil, policy).Run(ctx, LockGraph, Args{})
	if res.Status != StatusUnsupported || res.Reason != ReasonPolicyDenied ||
		len(res.Rows) != 0 || res.Version != databaseLockGraphVersion {
		t.Fatalf("database-scoped lock_graph = %s %q v=%s rows %v; want denied, no rows",
			res.Status, res.Reason, res.Version, res.Rows)
	}
	if strings.Contains(res.Text(20), strconv.Itoa(foreign)) {
		t.Fatalf("the denial names the foreign pid %d: %s", foreign, res.Text(20))
	}
}
