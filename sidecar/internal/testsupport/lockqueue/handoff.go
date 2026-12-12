package lockqueue

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Handoff is a lock wait whose blocker changes, for tests of readers that
// pair session activity with the live lock state. Before Move, Waiter waits
// for Table1, which Old holds, and New is connected and idle. Move has New
// take Table2 (idle in transaction), Old commit, Waiter go on to wait for
// Table2 behind New in the same statement, and Late (a new session) queue
// behind New too. Activity read before Move shows Waiter waiting and New
// idle; the lock state after it has New blocking Waiter and Late. The
// fields are backend pids; Late is set by Move.
type Handoff struct {
	Table1, Table2 string
	Old, New       int
	Waiter, Late   int

	dsn              string
	admin            *pgx.Conn
	oldConn, newConn *pgx.Conn
}

// waitsForSQL reports a session waiting for a relation lock on $2.
const waitsForSQL = `SELECT EXISTS (SELECT 1 FROM pg_locks
	WHERE pid = $1 AND NOT granted AND locktype = 'relation'
	  AND relation = $2::regclass)`

// StartHandoff creates prefix_1 and prefix_2 (replacing leftovers) and the
// wait before the handoff. Every session ends, and both tables are
// dropped, when the test ends.
func StartHandoff(t testing.TB, dsn, prefix string) *Handoff {
	t.Helper()
	admin := connect(t, dsn)
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	h := &Handoff{Table1: prefix + "_1", Table2: prefix + "_2", dsn: dsn, admin: admin}
	for _, table := range []string{h.Table1, h.Table2} {
		createTable(t, admin, table)
	}
	h.oldConn, h.Old = holder(t, dsn)
	mustExec(t, h.oldConn, "BEGIN")
	mustExec(t, h.oldConn, "LOCK TABLE "+h.Table1+" IN ACCESS EXCLUSIVE MODE")
	h.newConn, h.New = holder(t, dsn)
	h.Waiter = start(t, dsn, "DO $$BEGIN PERFORM 1 FROM "+h.Table1+
		"; PERFORM 1 FROM "+h.Table2+"; END$$")
	await(t, admin, h.Waiter, waitsForSQL, h.Table1)
	return h
}

// Move hands the wait over to New, as the type describes, and returns
// once Waiter and Late both wait for Table2.
func (h *Handoff) Move(t testing.TB) {
	t.Helper()
	mustExec(t, h.newConn, "BEGIN")
	mustExec(t, h.newConn, "LOCK TABLE "+h.Table2+" IN ACCESS EXCLUSIVE MODE")
	mustExec(t, h.oldConn, "COMMIT")
	await(t, h.admin, h.Waiter, waitsForSQL, h.Table2)
	h.Late = start(t, h.dsn, "SELECT count(*) FROM "+h.Table2)
	await(t, h.admin, h.Late, waitsForSQL, h.Table2)
}

// holder is an interactive session (its pid with it), closed at cleanup;
// closing it ends any transaction it left open.
func holder(t testing.TB, dsn string) (*pgx.Conn, int) {
	t.Helper()
	conn := connect(t, dsn)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	var pid int
	if err := conn.QueryRow(context.Background(),
		"SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatalf("lockqueue: backend pid: %v", err)
	}
	return conn, pid
}
