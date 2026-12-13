package lockqueue

import (
	"context"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Readers is a DDL waiting behind sessions that read its table, for tests
// that change a blocker while a reader of the lock state runs: each of
// PIDs holds ACCESS SHARE on Table idle in transaction, and DDL waits for
// ACCESS EXCLUSIVE behind them all. Work has a reader run a statement
// (active, still holding its lock); Commit has one commit (idle, in no
// transaction, holding none). The fields are backend pids.
type Readers struct {
	Table string
	PIDs  []int
	DDL   int

	admin *pgx.Conn
	conns []*pgx.Conn
}

// StartReaders creates table (replacing a leftover) and the wait. Every
// session ends, and the table is dropped, when the test ends.
func StartReaders(t testing.TB, dsn, table string, readers int) *Readers {
	t.Helper()
	admin := connect(t, dsn)
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	createTable(t, admin, table)
	r := &Readers{Table: table, admin: admin}
	for range readers {
		conn, pid := holder(t, dsn)
		mustExec(t, conn, "BEGIN")
		mustExec(t, conn, "SELECT count(*) FROM "+table)
		r.conns, r.PIDs = append(r.conns, conn), append(r.PIDs, pid)
	}
	r.DDL = start(t, dsn, "ALTER TABLE "+table+" ADD COLUMN lockqueue_extra int")
	await(t, admin, r.DDL, waitsForSQL, table)
	return r
}

// activeSQL reports a session running a statement.
const activeSQL = `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
	WHERE pid = $1 AND state = 'active')`

// Work has reader i run a statement in the background and returns once
// it runs; the reader still holds its lock.
func (r *Readers) Work(t testing.TB, i int) {
	t.Helper()
	startOn(t, r.conns[i], "SELECT pg_sleep(60)")
	await(t, r.admin, r.PIDs[i], activeSQL)
}

// notBlockedBySQL reports that pid $1 does not wait for pid $2.
const notBlockedBySQL = `SELECT NOT ($2 = ANY (pg_blocking_pids($1)))`

// Commit has reader i commit and returns once DDL no longer waits for it.
func (r *Readers) Commit(t testing.TB, i int) {
	t.Helper()
	mustExec(t, r.conns[i], "COMMIT")
	await(t, r.admin, r.DDL, notBlockedBySQL, r.PIDs[i])
}

// Advisory is a wait for a session advisory lock: Holder took it and is
// idle, in no transaction, and Waiter waits for it. The fields are pids.
type Advisory struct {
	Key            int64
	Holder, Waiter int
}

// blockedBySQL reports that pid $1 waits for pid $2.
const blockedBySQL = `SELECT $2 = ANY (pg_blocking_pids($1))`

// StartAdvisory has a new session take advisory lock key and another wait
// for it. Both sessions end, and the lock is released, when the test ends.
func StartAdvisory(t testing.TB, dsn string, key int64) *Advisory {
	t.Helper()
	admin := connect(t, dsn)
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	lock := "SELECT pg_advisory_lock(" + strconv.FormatInt(key, 10) + ")"
	conn, pid := holder(t, dsn)
	mustExec(t, conn, lock)
	a := &Advisory{Key: key, Holder: pid, Waiter: start(t, dsn, lock)}
	await(t, admin, a.Waiter, blockedBySQL, a.Holder)
	return a
}

// RowWait is a wait on a row: Holder updated Table's row in an open
// transaction and Waiter updates it too, so Waiter waits for Holder's
// transaction id (a lock pg_locks shows with no database). The fields
// are backend pids.
type RowWait struct {
	Table          string
	Holder, Waiter int
}

// StartRowWait creates table (replacing a leftover) with one row and the
// wait. Every session ends, and the table is dropped, when the test ends.
func StartRowWait(t testing.TB, dsn, table string) *RowWait {
	t.Helper()
	admin := connect(t, dsn)
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	createTable(t, admin, table)
	mustExec(t, admin, "INSERT INTO "+table+" VALUES (1)")
	conn, pid := holder(t, dsn)
	mustExec(t, conn, "BEGIN")
	mustExec(t, conn, "UPDATE "+table+" SET id = 2")
	w := &RowWait{Table: table, Holder: pid,
		Waiter: start(t, dsn, "UPDATE "+table+" SET id = 3")}
	await(t, admin, w.Waiter, blockedBySQL, w.Holder)
	return w
}

// createTable creates table (id int), dropping a leftover first, and
// drops it when the test ends.
func createTable(t testing.TB, admin *pgx.Conn, table string) {
	t.Helper()
	mustExec(t, admin, "DROP TABLE IF EXISTS "+table)
	mustExec(t, admin, "CREATE TABLE "+table+" (id int)")
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP TABLE IF EXISTS "+table)
	})
}
