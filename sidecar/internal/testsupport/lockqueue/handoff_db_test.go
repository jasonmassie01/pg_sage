package lockqueue

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/testdb"
)

// sessionState is one session's activity, read in its own transaction.
func sessionState(t *testing.T, conn *pgx.Conn, pid int) (state, wait string) {
	t.Helper()
	if err := conn.QueryRow(context.Background(), `SELECT coalesce(state, ''),
		coalesce(wait_event_type, '') FROM pg_stat_activity WHERE pid = $1`,
		pid).Scan(&state, &wait); err != nil {
		t.Fatalf("activity of %d: %v", pid, err)
	}
	return state, wait
}

func checkBlockedBy(t *testing.T, conn *pgx.Conn, pid int, want ...int) {
	t.Helper()
	if got := blockingPids(t, conn, pid); !slices.Equal(got, want) {
		t.Errorf("pid %d blocked by %v, want %v", pid, got, want)
	}
}

// State transition: before Move the waiter waits for Old and New is idle;
// after it New, idle in transaction, blocks the waiter and Late, and Old
// holds no lock on Table1.
func TestHandoff_MovesTheWaitToTheNewHolder(t *testing.T) {
	dsn := testdb.SkipUnlessLive(t)
	conn := observer(t, dsn)
	h := StartHandoff(t, dsn, "public.lq_handoff")
	checkBlockedBy(t, conn, h.Waiter, h.Old)
	if state, _ := sessionState(t, conn, h.New); state != "idle" {
		t.Fatalf("New %d before Move is %q, want idle", h.New, state)
	}
	h.Move(t)
	checkBlockedBy(t, conn, h.Waiter, h.New)
	checkBlockedBy(t, conn, h.Late, h.New)
	if state, _ := sessionState(t, conn, h.New); state != "idle in transaction" {
		t.Errorf("New %d after Move is %q, want idle in transaction", h.New, state)
	}
	for _, pid := range []int{h.Waiter, h.Late} {
		if state, wait := sessionState(t, conn, pid); state != "active" || wait != "Lock" {
			t.Errorf("pid %d after Move is %q waiting on %q, want active on Lock",
				pid, state, wait)
		}
	}
	if locks := relationLocks(t, conn, h.Table1); slices.ContainsFunc(locks,
		func(l relationLock) bool { return l.pid == h.Old }) {
		t.Errorf("Old %d still locks %s: %+v", h.Old, h.Table1, locks)
	}
}

// Cleanup ends every session and drops both tables.
func TestHandoff_CleanupEndsSessionsAndDropsTheTables(t *testing.T) {
	dsn := testdb.SkipUnlessLive(t)
	conn := observer(t, dsn)
	var h *Handoff
	t.Run("handoff", func(t *testing.T) {
		h = StartHandoff(t, dsn, "public.lq_handoff_cleanup")
		h.Move(t)
	})
	if h == nil || h.Late == 0 {
		t.Fatal("the handoff did not complete")
	}
	pids := []int{h.Old, h.New, h.Waiter, h.Late}
	deadline := time.Now().Add(10 * time.Second)
	for liveSessions(t, conn, pids) != 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if got := liveSessions(t, conn, pids); got != 0 {
		t.Errorf("%d handoff sessions outlived the test", got)
	}
	for _, table := range []string{h.Table1, h.Table2} {
		if tableExists(t, conn, table) {
			t.Errorf("%s outlived the test", table)
		}
	}
}
