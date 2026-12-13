package analyzer

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/testsupport/lockqueue"
)

// Activity-lock races: a statement's session activity is one snapshot,
// taken at its first read, while pg_locks and pg_blocking_pids() are read
// live. These tests run lockChainQuery as the analyzer does (one
// statement, on a session of its own) and change the lock state while
// the statement is held at one of its reads (lockqueue.Tracer).

// tracedChains runs sql (lockChainQuery, instrumented) through tr, held
// at `at` while during runs, and returns its chains and the pids its
// pg_blocking_pids() calls read for.
func tracedChains(t *testing.T, tr *lockqueue.Tracer, at lockqueue.Point, sql string,
	during func()) ([]LockChain, []int) {
	t.Helper()
	var chains []LockChain
	calls := tr.Run(t, at, during, func(ctx context.Context, conn *pgx.Conn) error {
		rows, err := conn.Query(ctx, sql)
		if err != nil {
			return err
		}
		chains, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (LockChain, error) {
			return scanLockChain(row)
		})
		return err
	})
	return chains, calls
}

// chainsOn runs lockChainQuery on a session of its own on dsn's database.
func chainsOn(t *testing.T, dsn string) []LockChain {
	t.Helper()
	chains, _ := tracedChains(t, lockqueue.NewTracer(t, dsn), lockqueue.NoHold,
		lockChainQuery, nil)
	return chains
}

// activityOf reads pid's state and backend_start on a session of its own.
func activityOf(t *testing.T, dsn string, pid int) (string, time.Time) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close(ctx)
	var state string
	var start time.Time
	if err := conn.QueryRow(ctx, `SELECT coalesce(state, ''), backend_start
		FROM pg_stat_activity WHERE pid = $1`, pid).Scan(&state, &start); err != nil {
		t.Fatalf("activity of %d: %v", pid, err)
	}
	return state, start
}

func chainRootedAt(chains []LockChain, pid int) *LockChain {
	for i := range chains {
		if chains[i].RootBlockerPID == pid {
			return &chains[i]
		}
	}
	return nil
}

// checkRoot asserts the chain rooted at pid: its state, a query holding
// query, and the sessions it blocks: every pid of blocked, and none but
// those and the pids of maybe.
func checkRoot(t *testing.T, chains []LockChain, pid int, state, query string,
	blocked []int, maybe ...int) {
	t.Helper()
	root := chainRootedAt(chains, pid)
	if root == nil {
		t.Errorf("no chain rooted at %d: %+v", pid, chains)
		return
	}
	got := root.BlockedPIDs
	extra := slices.DeleteFunc(slices.Clone(got), func(p int) bool {
		return slices.Contains(blocked, p) || slices.Contains(maybe, p)
	})
	missing := slices.DeleteFunc(slices.Clone(blocked), func(p int) bool {
		return slices.Contains(got, p)
	})
	if root.RootBlockerState != state || !strings.Contains(root.RootBlockerQuery, query) ||
		len(extra) != 0 || len(missing) != 0 || root.TotalBlocked != len(got) {
		t.Errorf("root %d = state %q, query %q, blocks %v (total %d); want %q, a query "+
			"with %q, blocking %v (and maybe %v)", pid, root.RootBlockerState,
			root.RootBlockerQuery, got, root.TotalBlocked, state, query, blocked, maybe)
	}
}

// The statement is held at its first pg_blocking_pids() call, after the
// waiters are read, while one blocker starts a statement (Readers.Work:
// active, still holding its lock) and another takes over a wait
// (Handoff.Move: New, idle before, takes Table2 and Waiter waits for it).
// Before the fix the plan read the activity first, so the roots were
// described as they were before: the reader idle in transaction, New
// idle (in no transaction) with its previous statement. The chains must
// describe the roots as the lock state they block by shows them.
func TestLockChainQuery_DescribesTheBlockersAfterTheirLocks(t *testing.T) {
	dsn := testdb.SkipUnlessLive(t)
	h := lockqueue.StartHandoff(t, dsn, "public.lch_handoff")
	r := lockqueue.StartReaders(t, dsn, "public.lch_readers", 1)
	tr := lockqueue.NewTracer(t, dsn)
	chains, calls := tracedChains(t, tr, lockqueue.AtBlockingPids,
		lockqueue.Instrument(t, lockChainQuery), func() { r.Work(t, 0); h.Move(t) })
	checkRoot(t, chains, r.PIDs[0], "active", "SELECT pg_sleep(60)", []int{r.DDL})
	// Late queued after the waiters were read: it may be missing.
	checkRoot(t, chains, h.New, "idle in transaction", "LOCK TABLE "+h.Table2,
		[]int{h.Waiter}, h.Late)
	_, newStart := activityOf(t, dsn, h.New)
	if root := chainRootedAt(chains, h.New); root != nil &&
		!root.RootBlockerBackendStart.Equal(newStart) {
		t.Errorf("New %d backend_start %v, want %v", h.New,
			root.RootBlockerBackendStart, newStart)
	}
	if old := chainRootedAt(chains, h.Old); old != nil {
		t.Errorf("Old %d, which released its lock, roots a chain: %+v", h.Old, *old)
	}
	if !slices.Contains(calls, h.Waiter) || !slices.Contains(calls, r.DDL) {
		t.Errorf("pg_blocking_pids() read for %v, want Waiter %d and DDL %d among them",
			calls, h.Waiter, r.DDL)
	}
}

// The reverse window: the statement is held at its snapshot clear, after
// every lock read, while one of the two readers the DDL waits for
// commits. Its hop was read while it held its lock; the activity, read
// after, shows it idle in no transaction, holding no lock. It must not
// be reported as an idle root; the reader still holding is.
func TestLockChainQuery_DropsAHopToABlockerIdleSinceItsLockWasRead(t *testing.T) {
	dsn := testdb.SkipUnlessLive(t)
	r := lockqueue.StartReaders(t, dsn, "public.lch_idle_hop", 2)
	tr := lockqueue.NewTracer(t, dsn)
	chains, calls := tracedChains(t, tr, lockqueue.AtClear,
		lockqueue.Instrument(t, lockChainQuery), func() { r.Commit(t, 0) })
	if gone := chainRootedAt(chains, r.PIDs[0]); gone != nil {
		t.Errorf("reader %d, idle since its lock was read, roots a chain: %+v",
			r.PIDs[0], *gone)
	}
	checkRoot(t, chains, r.PIDs[1], "idle in transaction", "SELECT count(*)", []int{r.DDL})
	if !slices.Contains(calls, r.DDL) {
		t.Errorf("pg_blocking_pids() read for %v, want DDL %d among them", calls, r.DDL)
	}
}

// A session advisory lock is the lock an idle session (in no transaction)
// holds: its holder stays the root of the wait.
func TestLockChainQuery_KeepsAnIdleHolderOfAnAdvisoryLock(t *testing.T) {
	dsn := testdb.SkipUnlessLive(t)
	a := lockqueue.StartAdvisory(t, dsn, 7340021)
	checkRoot(t, chainsOn(t, dsn), a.Holder, "idle", "pg_advisory_lock", []int{a.Waiter})
}

// Fleet isolation: a row-lock wait in another database (its transaction
// id lock has no database in pg_locks) is that database's chain, never
// this one's, and this database's check does not walk it: a waiter of
// another database is left out before pg_blocking_pids() reads for it.
func TestLockChainQuery_LeavesAnotherDatabasesRowWaitOut(t *testing.T) {
	dsn := testdb.SkipUnlessLive(t)
	otherDSN := testdb.CreateDatabase(t, "lch_other")
	w := lockqueue.StartRowWait(t, otherDSN, "public.lch_row")
	checkRoot(t, chainsOn(t, otherDSN), w.Holder, "idle in transaction", "UPDATE",
		[]int{w.Waiter})
	tr := lockqueue.NewTracer(t, dsn)
	here, calls := tracedChains(t, tr, lockqueue.NoHold,
		lockqueue.Instrument(t, lockChainQuery), nil)
	if root := chainRootedAt(here, w.Holder); root != nil {
		t.Fatalf("another database's row wait is a chain here: %+v", *root)
	}
	if slices.Contains(calls, w.Waiter) || slices.Contains(calls, w.Holder) {
		t.Fatalf("this database's check read pg_blocking_pids() for %v, among them the "+
			"other database's waiter %d or holder %d", calls, w.Waiter, w.Holder)
	}
}
