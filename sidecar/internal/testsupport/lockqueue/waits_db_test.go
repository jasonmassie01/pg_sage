package lockqueue

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/testdb"
)

// waitEvent is pid's wait event (empty when it waits for nothing).
func waitEvent(t *testing.T, conn *pgx.Conn, pid int) string {
	t.Helper()
	var event string
	if err := conn.QueryRow(context.Background(), `SELECT coalesce(wait_event, '')
		FROM pg_stat_activity WHERE pid = $1`, pid).Scan(&event); err != nil {
		t.Fatalf("wait event of %d: %v", pid, err)
	}
	return event
}

// State transitions: the DDL waits behind every reader; a reader that
// works is active and still blocks it; one that commits is idle, in no
// transaction, and blocks it no longer.
func TestReaders_WorkKeepsTheLockAndCommitReleasesIt(t *testing.T) {
	dsn := testdb.SkipUnlessLive(t)
	conn := observer(t, dsn)
	r := StartReaders(t, dsn, "public.lq_readers", 2)
	want := slices.Sorted(slices.Values(r.PIDs))
	if got := slices.Sorted(slices.Values(blockingPids(t, conn, r.DDL))); len(r.PIDs) != 2 ||
		!slices.Equal(got, want) {
		t.Fatalf("DDL %d blocked by %v, want both readers %v", r.DDL, got, want)
	}
	for _, pid := range r.PIDs {
		if state, _ := sessionState(t, conn, pid); state != "idle in transaction" {
			t.Fatalf("reader %d is %q, want idle in transaction", pid, state)
		}
	}
	r.Work(t, 0)
	if state, _ := sessionState(t, conn, r.PIDs[0]); state != "active" {
		t.Errorf("reader %d after Work is %q, want active", r.PIDs[0], state)
	}
	if got := blockingPids(t, conn, r.DDL); !slices.Contains(got, r.PIDs[0]) {
		t.Errorf("DDL blocked by %v after Work, want reader %d still", got, r.PIDs[0])
	}
	r.Commit(t, 1)
	if state, _ := sessionState(t, conn, r.PIDs[1]); state != "idle" {
		t.Errorf("reader %d after Commit is %q, want idle", r.PIDs[1], state)
	}
	checkBlockedBy(t, conn, r.DDL, r.PIDs[0])
}

// The advisory holder is idle, in no transaction, and still blocks the
// waiter, which waits on an advisory lock.
func TestAdvisory_AnIdleHolderBlocksTheWaiter(t *testing.T) {
	dsn := testdb.SkipUnlessLive(t)
	conn := observer(t, dsn)
	a := StartAdvisory(t, dsn, 7340018)
	checkBlockedBy(t, conn, a.Waiter, a.Holder)
	// An idle session waits for its client (Client), never for a lock.
	if state, wait := sessionState(t, conn, a.Holder); state != "idle" || wait == "Lock" {
		t.Errorf("holder %d is %q waiting on %q, want idle", a.Holder, state, wait)
	}
	if state, wait := sessionState(t, conn, a.Waiter); state != "active" || wait != "Lock" ||
		waitEvent(t, conn, a.Waiter) != "advisory" {
		t.Errorf("waiter %d is %q waiting on %q, want active on an advisory Lock",
			a.Waiter, state, wait)
	}
}

// The row waiter waits for the holder's transaction id, a lock pg_locks
// shows with no database.
func TestRowWait_WaitsForTheHoldersTransaction(t *testing.T) {
	dsn := testdb.SkipUnlessLive(t)
	conn := observer(t, dsn)
	w := StartRowWait(t, dsn, "public.lq_row")
	checkBlockedBy(t, conn, w.Waiter, w.Holder)
	var locktype string
	var noDatabase bool
	if err := conn.QueryRow(context.Background(), `SELECT locktype, database IS NULL
		FROM pg_locks WHERE pid = $1 AND NOT granted`, w.Waiter).
		Scan(&locktype, &noDatabase); err != nil {
		t.Fatalf("the waiter's request: %v", err)
	}
	if locktype != "transactionid" || !noDatabase {
		t.Errorf("waiter %d requests %s (no database: %v), want a transactionid with none",
			w.Waiter, locktype, noDatabase)
	}
}

// Cleanup ends every session (a working reader's statement too) and drops
// the tables.
func TestWaits_CleanupEndsSessionsAndDropsTheTables(t *testing.T) {
	dsn := testdb.SkipUnlessLive(t)
	conn := observer(t, dsn)
	var pids []int
	t.Run("waits", func(t *testing.T) {
		r := StartReaders(t, dsn, "public.lq_waits_cleanup", 1)
		r.Work(t, 0)
		a := StartAdvisory(t, dsn, 7340019)
		w := StartRowWait(t, dsn, "public.lq_waits_row")
		pids = append(r.PIDs, r.DDL, a.Holder, a.Waiter, w.Holder, w.Waiter)
	})
	if len(pids) != 6 {
		t.Fatalf("the waits did not start: %v", pids)
	}
	deadline := time.Now().Add(10 * time.Second)
	for liveSessions(t, conn, pids) != 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if got := liveSessions(t, conn, pids); got != 0 {
		t.Errorf("%d sessions outlived the test", got)
	}
	for _, table := range []string{"public.lq_waits_cleanup", "public.lq_waits_row"} {
		if tableExists(t, conn, table) {
			t.Errorf("%s outlived the test", table)
		}
	}
}
