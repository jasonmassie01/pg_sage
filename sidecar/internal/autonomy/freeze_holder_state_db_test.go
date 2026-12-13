package autonomy

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/custodian/freeze"
	"github.com/pg-sage/sidecar/internal/sre/probes"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// vacuum-02 on real PostgreSQL: a session holder's signal, cancel or
// terminate, is chosen from the pg_stat_activity row its evidence comes
// from (state, application, query, query start, the session's own XID and
// snapshot ages), and only while that row is still a holder by the
// reading's own definition, at or before the XID the reading found it at.
// The holders come from the sampler's reading, which a scan reuses for
// half the autonomy interval (WithSampleTTL) and which comes before the
// bloat confirmations and cap-failure reads; the session detail is read
// last. Before, the signal followed the reading's state while the
// evidence came from the later read, so a session that had moved on was
// answered for what it no longer did. Each test takes the reading, as the
// analyzer or the runway advisor does, moves the writer on, then scans,
// as the worker's tick does: the product's order, fixed by the test. They
// hold the exclusive server (see holderTables). Scans of one custodian
// that run at once: TestFreezeHolderConcurrentScansReadTheirOwnDetail.

// stateGateKey is the advisory lock a writer waits on to stay active.
const stateGateKey = 0x5a6e2

// heldWriter is a session idle in a READ COMMITTED transaction that
// updated a table: it holds the transaction's XID, and no snapshot.
type heldWriter struct {
	pid  int
	conn *pgxpool.Conn
}

func startWriter(t *testing.T, pool *pgxpool.Pool, table string) heldWriter {
	t.Helper()
	conn, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), "ROLLBACK")
		conn.Release()
	})
	w := heldWriter{pid: int(conn.Conn().PgConn().PID()), conn: conn}
	w.exec(t, "BEGIN ISOLATION LEVEL READ COMMITTED", "UPDATE "+table+" SET id = id + 1")
	return w
}

func (w heldWriter) exec(t *testing.T, statements ...string) {
	t.Helper()
	for _, sql := range statements {
		if _, err := w.conn.Exec(context.Background(), sql); err != nil {
			t.Fatalf("writer %d: %s: %v", w.pid, sql, err)
		}
	}
}

// runGated has the writer run a statement that waits on an advisory lock
// the test holds: the writer is active, still in its transaction, until
// the test ends and the lock is released.
func (w heldWriter) runGated(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	gate, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the gate: %v", err)
	}
	if _, err := gate.Exec(ctx, "SELECT pg_advisory_lock($1)", stateGateKey); err != nil {
		gate.Release()
		t.Fatalf("take the gate lock: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := w.conn.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", stateGateKey)
		done <- err
	}()
	t.Cleanup(func() {
		if _, err := gate.Exec(ctx, "SELECT pg_advisory_unlock($1)", stateGateKey); err != nil {
			t.Errorf("release the gate lock: %v", err)
		}
		gate.Release()
		if err := <-done; err != nil {
			t.Errorf("writer %d's gated statement: %v", w.pid, err)
		}
	})
	awaitLockWait(t, pool, w.pid)
}

// awaitLockWait waits until pid is active in a lock wait.
func awaitLockWait(t *testing.T, pool *pgxpool.Pool, pid int) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); {
		var waiting bool
		if err := pool.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1
			FROM pg_stat_activity WHERE pid = $1 AND state = 'active'
			  AND wait_event_type = 'Lock')`, pid).Scan(&waiting); err != nil {
			t.Fatalf("read writer %d's wait: %v", pid, err)
		}
		if waiting {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("writer %d never waited on the gate lock", pid)
}

// pinningWriter is two red tables that an idle writer pins at band's
// share of each table's age, on a database of the exclusive server;
// prepare, if any, runs before the writer starts. Under pinsAndFreezes
// the tables are frozen half the red burn before the writer's XID, so
// freezing them still helps and the scan proposes it.
func pinningWriter(t *testing.T, band shareBand, prepare func(*pgxpool.Pool)) (
	*pgxpool.Pool, []string, heldWriter) {
	t.Helper()
	pool := exclusiveAutonomyDB(t, "table XID ages against an idle writer's XID")
	holderSchema(t, pool)
	tables := holderTables(t, pool, "s", 2, "")
	if prepare != nil {
		prepare(pool)
	}
	burn := burnForRed(t, pool)
	if band == pinsAndFreezes {
		testdb.BurnXIDs(t, context.Background(), pool, burn/2)
	}
	w := startWriter(t, pool, tables[0])
	testdb.BurnXIDs(t, context.Background(), pool, burn)
	settleShares(t, pool, "SELECT age(backend_xid) FROM pg_stat_activity WHERE pid = $2",
		w.pid, map[string]shareBand{tables[0]: band, tables[1]: band})
	return pool, tables, w
}

// scanAfterMove takes the custodian's reading, checks that it has the
// writer idle in its transaction pinning every table, runs move with the
// writer as read, then scans (reusing the reading) and returns the scan's
// proposals.
func scanAfterMove(t *testing.T, pool *pgxpool.Pool, tables []string, w heldWriter,
	move func(read freeze.XminBlocker)) []Proposal {
	t.Helper()
	ctx := context.Background()
	c := NewPostgresFreezeCustodian(pool, "testdb", holderRedBuffer).WithSampleTTL(time.Hour)
	reading, err := c.Sampler().Read(ctx)
	if err != nil {
		t.Fatalf("take the reading: %v", err)
	}
	move(requirePinningWriter(t, reading, tables, w.pid))
	proposals, err := c.Scan(ctx)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	return proposals
}

// requirePinningWriter fails unless the reading's oldest holder is the
// writer, idle in its transaction, and it pins every table; it returns
// that holder.
func requirePinningWriter(t *testing.T, reading FreezeReading, tables []string,
	pid int) freeze.XminBlocker {
	t.Helper()
	holder := freeze.PinningCandidate(reading.Holders, false)
	if holder == nil || holder.Kind != freeze.HolderSession || holder.PID != pid ||
		holder.State != "idle in transaction" {
		t.Fatalf("reading's oldest holder = %#v, want writer %d idle in transaction",
			holder, pid)
	}
	for _, table := range tables {
		h := horizonOf(reading.Horizons, table)
		if h == nil || !freeze.Pins(holder.XminAge, h.XIDAge) {
			t.Fatalf("reading: writer %d at age %d does not pin %s (%#v)",
				pid, holder.XminAge, table, h)
		}
	}
	return *holder
}

func horizonOf(horizons []probes.FreezeHorizon, table string) *probes.FreezeHorizon {
	for i := range horizons {
		if horizons[i].Schema+"."+horizons[i].Table == table {
			return &horizons[i]
		}
	}
	return nil
}

func requireNotSignalled(t *testing.T, proposals []Proposal, pid int, why string) {
	t.Helper()
	for _, b := range fixtureProposals(proposals, "freeze_blocker") {
		if b.Evidence["pid"] == pid {
			t.Fatalf("writer %d %s, yet the custodian proposes %q (%s) with state %v, "+
				"query %v, own XID age %v", pid, why, b.SQL, b.ResponseKind,
				b.Evidence["state"], b.Evidence["query"], b.Evidence["backend_xid_age"])
		}
	}
}

// requireFreezesRemain fails unless every table still gets its freeze,
// planned from the reading in which the writer pinned it: a writer that
// is not signalled leaves the rest of the scan as it was.
func requireFreezesRemain(t *testing.T, proposals []Proposal, tables []string, pid int) {
	t.Helper()
	freezes := fixtureProposals(proposals, "freeze")
	for _, table := range tables {
		found := false
		for _, f := range freezes {
			holder, _ := f.Evidence["xmin_holder"].(map[string]any)
			found = found || (len(f.TargetObjects) == 1 && f.TargetObjects[0] == table &&
				f.SQL != "" && holder["pid"] == pid)
		}
		if !found {
			t.Fatalf("no freeze of %s pinned by writer %d among %#v", table, pid, freezes)
		}
	}
}

// A writer that runs a statement again after the reading (one that waits
// on a lock, still in its transaction) is canceled, as an active session
// is: the cancel ends its transaction. A terminate is for a session idle
// in a transaction, which this one no longer is. The evidence is that
// statement's, in the state the signal was chosen from.
func TestFreezeHolderActiveAgainIsCanceledFromItsCurrentState(t *testing.T) {
	pool, tables, w := pinningWriter(t, pinsAll, nil)

	proposals := scanAfterMove(t, pool, tables, w, func(freeze.XminBlocker) {
		w.runGated(t, pool)
	})

	blockers := fixtureProposals(proposals, "freeze_blocker")
	if len(blockers) != 1 || blockers[0].Evidence["pid"] != w.pid {
		t.Fatalf("holder proposals = %#v, want one naming writer %d", blockers, w.pid)
	}
	b := blockers[0]
	query, _ := b.Evidence["query"].(string)
	if b.SQL != fmt.Sprintf("SELECT pg_cancel_backend(%d)", w.pid) ||
		b.ResponseKind != string(freeze.ResponseCancelBlocker) ||
		b.Evidence["state"] != "active" || !strings.Contains(query, "pg_advisory_xact_lock") {
		t.Fatalf("writer %d is active in %q, yet the proposal is %q (%s) with state %v: "+
			"want the cancel an active session gets, and the state it is in", w.pid, query,
			b.SQL, b.ResponseKind, b.Evidence["state"])
	}
}

// A writer that committed after the reading holds nothing: there is
// nothing to signal (before, it was terminated as idle in a transaction).
func TestFreezeHolderThatCommittedIsNotSignalled(t *testing.T) {
	pool, tables, w := pinningWriter(t, pinsAndFreezes, nil)

	proposals := scanAfterMove(t, pool, tables, w, func(freeze.XminBlocker) {
		w.exec(t, "COMMIT")
	})

	requireNotSignalled(t, proposals, w.pid, "committed after the reading and holds nothing")
	requireFreezesRemain(t, proposals, tables, w.pid)
}

// A writer that began another transaction after the reading holds an XID
// younger than the one that pinned the tables, however many XIDs the
// cluster consumed since: here enough that the new XID is older than the
// age the reading measured, though it pins neither table. The hold is
// compared by XID at one age reference, never by ages taken at two.
func TestFreezeHolderInANewTransactionIsNotSignalled(t *testing.T) {
	pool, tables, w := pinningWriter(t, pinsAndFreezes, nil)

	proposals := scanAfterMove(t, pool, tables, w, func(read freeze.XminBlocker) {
		w.exec(t, "COMMIT", "BEGIN ISOLATION LEVEL READ COMMITTED",
			"UPDATE "+tables[1]+" SET id = id + 1")
		testdb.BurnXIDs(t, context.Background(), pool, int(read.XminAge)+20)
		requireYoungerHoldPastTheReadAge(t, pool, w.pid, read.XminAge, tables)
	})

	requireNotSignalled(t, proposals, w.pid,
		"began a new transaction after the reading, its XID younger than the one that pinned")
	requireFreezesRemain(t, proposals, tables, w.pid)
}

// requireYoungerHoldPastTheReadAge fails unless pid's XID is now at least
// readAge old and pins none of tables: what an age compared across two
// references would take for the hold the reading found.
func requireYoungerHoldPastTheReadAge(t *testing.T, pool *pgxpool.Pool, pid int,
	readAge int64, tables []string) {
	t.Helper()
	for _, table := range tables {
		var xidAge, tableAge int64
		if err := pool.QueryRow(context.Background(), `SELECT age(a.backend_xid)::bigint,
			age(c.relfrozenxid)::bigint FROM pg_stat_activity a, pg_class c
			WHERE a.pid = $1 AND c.oid = $2::regclass`, pid, table).
			Scan(&xidAge, &tableAge); err != nil {
			t.Fatalf("read writer %d's new XID against %s: %v", pid, table, err)
		}
		if xidAge < readAge || freeze.Pins(xidAge, tableAge) {
			t.Fatalf("fixture: writer %d's new XID is %d old (the reading's %d), %s is %d "+
				"old: want at least the reading's age, pinning nothing", pid, xidAge, readAge,
				table, tableAge)
		}
	}
}

// A writer that names itself a protected application after the reading
// (pg_dump) is never signalled: protection is read from the row the
// signal is chosen from, and the holder is escalated under its name now.
func TestFreezeHolderNamedProtectedSinceIsEscalated(t *testing.T) {
	pool, tables, w := pinningWriter(t, pinsAll, nil)

	proposals := scanAfterMove(t, pool, tables, w, func(freeze.XminBlocker) {
		w.exec(t, "SET application_name = 'pg_dump'")
	})

	blockers := fixtureProposals(proposals, "freeze_blocker")
	if len(blockers) != 1 || blockers[0].Evidence["pid"] != w.pid {
		t.Fatalf("holder proposals = %#v, want one naming writer %d", blockers, w.pid)
	}
	b := blockers[0]
	if b.SQL != "" || b.ResponseKind != string(freeze.ResponseEscalateHolder) ||
		b.Evidence["app_name"] != "pg_dump" || b.Evidence["protected"] != true ||
		!strings.Contains(b.Plan, "(pg_dump)") {
		t.Fatalf("writer %d runs as pg_dump now, yet the proposal is %q (%s) with app %v, "+
			"protected %v: want an escalation, never a signal", w.pid, b.SQL, b.ResponseKind,
			b.Evidence["app_name"], b.Evidence["protected"])
	}
}
