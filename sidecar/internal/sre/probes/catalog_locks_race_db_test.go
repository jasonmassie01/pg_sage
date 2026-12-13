package probes

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/testsupport/lockqueue"
)

// Activity-lock races: a statement's session activity is one snapshot,
// taken at its first read, while pg_locks and pg_blocking_pids() are read
// live. These tests run the lock probes' SQL as the runner does (a
// read-only transaction with the probe's settings, on a session of its
// own) and change the lock state while the statement is held at one of
// its reads (lockqueue.Tracer).

// lockSQL is each lock probe statement by name: lock_graph_database is
// lock_graph under a database-scoped policy.
func lockSQL() map[string]string {
	return map[string]string{"lock_chains": lockChainsSQL, "lock_graph": lockGraphSQL,
		"lock_graph_database": databaseLockGraphSQL}
}

func lockProbeID(name string) ID {
	if name == "lock_chains" {
		return LockChains
	}
	return LockGraph
}

// probeRows runs a lock probe statement as the runner does into res.
func probeRows(id ID, sql string, res *Result) func(context.Context, *pgx.Conn) error {
	return func(ctx context.Context, conn *pgx.Conn) error {
		tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		// A held statement waits for an advisory lock: the timeouts allow it.
		if _, err := tx.Exec(ctx, sessionSettingsSQL, "30000ms", "30000ms"); err != nil {
			return err
		}
		spec, _ := Catalog().Spec(id)
		rows, err := tx.Query(ctx, sql, spec.MaxRows+1)
		if err != nil {
			return err
		}
		*res, err = collect(rows, spec, Result{ProbeID: id, Version: spec.Version})
		res.Status = StatusOK
		return err
	}
}

// tracedProbe runs the named statement through tr, held at `at` while
// during runs, and returns its result and the pids its
// pg_blocking_pids() calls read for.
func tracedProbe(t *testing.T, tr *lockqueue.Tracer, at lockqueue.Point, name string,
	during func()) (Result, []int) {
	t.Helper()
	var res Result
	calls := tr.Run(t, at, during, probeRows(lockProbeID(name),
		lockqueue.Instrument(t, lockSQL()[name]), &res))
	return res, calls
}

func rootsOf(t *testing.T, res Result) []LockRoot {
	t.Helper()
	roots, err := LockRoots(res)
	if err != nil {
		t.Fatalf("lock_chains: %v", err)
	}
	return roots
}

// edgesOf decodes a lock_graph result; a row whose blocker is outside the
// database fails the test (every blocker here is local).
func edgesOf(t *testing.T, name string, res Result) []LockEdge {
	t.Helper()
	for _, row := range res.Rows {
		if outside, _ := row["_outside_scope"].(bool); outside {
			t.Errorf("%s: a blocker outside the database: %v", name, row)
		}
	}
	edges, err := LockEdges(res)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return edges
}

// checkRoot asserts lock_chains' root pid: its state and how many it
// blocks (lo to hi).
func checkRoot(t *testing.T, roots []LockRoot, pid int, state string, lo, hi int) {
	t.Helper()
	i := slices.IndexFunc(roots, func(r LockRoot) bool { return r.PID == pid })
	if i < 0 {
		t.Errorf("lock_chains has no root %d: %+v", pid, roots)
		return
	}
	r := roots[i]
	if r.State != state || r.Kind != "backend" || r.TotalBlocked < lo ||
		r.TotalBlocked > hi || r.ChainDepth != 1 {
		t.Errorf("lock_chains root %d = %+v; want backend %q blocking %d to %d at depth 1",
			pid, r, state, lo, hi)
	}
}

func hasRoot(roots []LockRoot, pid int) bool {
	return slices.ContainsFunc(roots, func(r LockRoot) bool { return r.PID == pid })
}

// edgesFrom are the edges in which waiter waits.
func edgesFrom(edges []LockEdge, waiter int) []LockEdge {
	return slices.DeleteFunc(slices.Clone(edges), func(e LockEdge) bool {
		return e.WaiterPID != waiter
	})
}

// The statement is held at its first pg_blocking_pids() call, after the
// waits are read, while a reader the DDL waits for starts a statement
// (Readers.Work: active, still holding its lock) and a wait moves to a
// new holder (Handoff.Move: New, idle before, takes Table2 and Waiter,
// which waited for Old's Table1, waits for it). Before the fix the plans
// read the activity first and described the blockers as they were: the
// reader idle in transaction, New idle in no transaction. Each statement
// must describe them as the lock state shows them, and lock_graph must
// not pair Waiter's lock read before the move (Table1) with New.
func TestLockProbes_DescribeTheBlockersAfterTheirLocks(t *testing.T) {
	dsn := testdb.SkipUnlessLive(t)
	for name := range lockSQL() {
		t.Run(name, func(t *testing.T) {
			h := lockqueue.StartHandoff(t, dsn, "public.sre_race_handoff")
			r := lockqueue.StartReaders(t, dsn, "public.sre_race_readers", 1)
			res, _ := tracedProbe(t, lockqueue.NewTracer(t, dsn), lockqueue.AtBlockingPids,
				name, func() { r.Work(t, 0); h.Move(t) })
			if name == "lock_chains" {
				roots := rootsOf(t, res)
				checkRoot(t, roots, r.PIDs[0], "active", 1, 1)
				// Late queued after the waits were read: it may be missing.
				checkRoot(t, roots, h.New, "idle in transaction", 1, 2)
				if hasRoot(roots, h.Old) {
					t.Errorf("Old %d, which released its lock, is a root: %+v", h.Old, roots)
				}
				return
			}
			checkMovedEdges(t, name, edgesOf(t, name, res), h, r)
		})
	}
}

func checkMovedEdges(t *testing.T, name string, edges []LockEdge, h *lockqueue.Handoff,
	r *lockqueue.Readers) {
	t.Helper()
	ddl := edgesFrom(edges, r.DDL)
	if len(ddl) != 1 || ddl[0].BlockerPID != r.PIDs[0] || ddl[0].BlockerState != "active" ||
		ddl[0].BlockerWaiting || ddl[0].LockType != "relation" ||
		ddl[0].RequestedMode != "AccessExclusiveLock" || ddl[0].Relation != r.Table {
		t.Errorf("%s: DDL %d waits in %+v; want one edge to reader %d, active, "+
			"AccessExclusiveLock on %s", name, r.DDL, ddl, r.PIDs[0], r.Table)
	}
	for _, e := range edgesFrom(edges, h.Waiter) {
		if e.BlockerPID != h.New || e.Relation != h.Table2 ||
			e.BlockerState != "idle in transaction" {
			t.Errorf("%s: Waiter %d edge %+v; any edge must be New %d's lock on %s, idle "+
				"in transaction", name, h.Waiter, e, h.New, h.Table2)
		}
	}
	for _, e := range edges {
		if e.BlockerPID == h.Old {
			t.Errorf("%s: Old %d, which released its lock, blocks: %+v", name, h.Old, e)
		}
	}
}

// The reverse window: the statement is held at its snapshot clear, after
// every lock read, while one of the two readers the DDL waits for
// commits. Its edge was read while it held its lock; the activity, read
// after, shows it idle in no transaction, holding no lock. Neither the
// root nor an edge may name it; the reader still holding stays.
func TestLockProbes_DropAHopToABlockerIdleSinceItsLockWasRead(t *testing.T) {
	dsn := testdb.SkipUnlessLive(t)
	for name := range lockSQL() {
		t.Run(name, func(t *testing.T) {
			r := lockqueue.StartReaders(t, dsn, "public.sre_race_idle", 2)
			res, _ := tracedProbe(t, lockqueue.NewTracer(t, dsn), lockqueue.AtClear, name,
				func() { r.Commit(t, 0) })
			if name == "lock_chains" {
				roots := rootsOf(t, res)
				if hasRoot(roots, r.PIDs[0]) {
					t.Errorf("reader %d, idle since its lock was read, is a root: %+v",
						r.PIDs[0], roots)
				}
				checkRoot(t, roots, r.PIDs[1], "idle in transaction", 1, 1)
				return
			}
			ddl := edgesFrom(edgesOf(t, name, res), r.DDL)
			if len(ddl) != 1 || ddl[0].BlockerPID != r.PIDs[1] ||
				ddl[0].BlockerState != "idle in transaction" {
				t.Errorf("%s: DDL %d waits in %+v; want one edge, to reader %d", name, r.DDL,
					ddl, r.PIDs[1])
			}
		})
	}
}

// A session advisory lock is the lock an idle session (in no transaction)
// holds: its holder stays the root of the wait and its edge's blocker.
func TestLockProbes_KeepAnIdleHolderOfAnAdvisoryLock(t *testing.T) {
	dsn := testdb.SkipUnlessLive(t)
	a := lockqueue.StartAdvisory(t, dsn, 7340022)
	tr := lockqueue.NewTracer(t, dsn)
	for name := range lockSQL() {
		res, _ := tracedProbe(t, tr, lockqueue.NoHold, name, nil)
		if name == "lock_chains" {
			checkRoot(t, rootsOf(t, res), a.Holder, "idle", 1, 1)
			continue
		}
		edges := edgesFrom(edgesOf(t, name, res), a.Waiter)
		if len(edges) != 1 || edges[0].BlockerPID != a.Holder ||
			edges[0].BlockerState != "idle" || edges[0].LockType != "advisory" {
			t.Errorf("%s: Waiter %d waits in %+v; want one advisory edge to the idle "+
				"holder %d", name, a.Waiter, edges, a.Holder)
		}
	}
}

// Fleet isolation and cost: a row-lock wait in another database (its
// transaction id lock has no database in pg_locks) is neither reported
// nor walked here: its waiter is left out before pg_blocking_pids() reads
// for it, so one database's probe does not walk every other's row waits.
func TestLockProbes_WalkNoRowWaitOfAnotherDatabase(t *testing.T) {
	dsn := testdb.SkipUnlessLive(t)
	w := lockqueue.StartRowWait(t, testdb.CreateDatabase(t, "sre_race_other"),
		"public.sre_race_row")
	tr := lockqueue.NewTracer(t, dsn)
	for name := range lockSQL() {
		res, calls := tracedProbe(t, tr, lockqueue.NoHold, name, nil)
		if slices.Contains(calls, w.Waiter) || slices.Contains(calls, w.Holder) {
			t.Errorf("%s read pg_blocking_pids() for %v, among them the other database's "+
				"waiter %d or holder %d", name, calls, w.Waiter, w.Holder)
		}
		if name == "lock_chains" {
			if hasRoot(rootsOf(t, res), w.Holder) {
				t.Errorf("lock_chains reports the other database's holder %d", w.Holder)
			}
			continue
		}
		if len(edgesFrom(edgesOf(t, name, res), w.Waiter)) != 0 {
			t.Errorf("%s reports the other database's waiter %d", name, w.Waiter)
		}
	}
}
