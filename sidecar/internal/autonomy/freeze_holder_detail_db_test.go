package autonomy

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/custodian/freeze"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// vacuum-02 on real PostgreSQL, the session detail the custodian reads
// before it signals a holder: the reading's own backend (PID and backend
// start), still a holder by the reading's own definition, read into a
// copy of the reading's holder that no other scan shares.

// A writer that committed after the reading and now runs a lazy VACUUM is
// no holder: PROC_IN_VACUUM keeps the VACUUM's snapshot out of every
// horizon, and the reading's query skips a backend that
// pg_stat_progress_vacuum lists. An older transaction runs in another
// database, so the VACUUM's backend_xmin is at or before the XID the
// reading found: no comparison of the two holds tells them apart.
func TestFreezeHolderNowInALazyVacuumIsNotSignalled(t *testing.T) {
	pool, tables, w := pinningWriter(t, pinsAndFreezes, func(pool *pgxpool.Pool) {
		bloatTestExec(t, pool, `CREATE TABLE hfx.slow WITH (autovacuum_enabled = false) AS
			SELECT g AS id FROM generate_series(1, 200000) g;
			DELETE FROM hfx.slow WHERE id % 2 = 0`)
		olderTransactionElsewhere(t)
	})

	proposals := scanAfterMove(t, pool, tables, w, func(freeze.XminBlocker) {
		xid := backendXID(t, pool, w.pid)
		w.exec(t, "COMMIT")
		vacuumSlowly(t, pool, w.conn, "hfx.slow")
		requireSnapshotAtOrBefore(t, pool, w.pid, xid)
	})

	requireNotSignalled(t, proposals, w.pid,
		"committed and runs a lazy VACUUM, whose snapshot holds no horizon")
	requireFreezesRemain(t, proposals, tables, w.pid)
}

// olderTransactionElsewhere keeps a transaction with an XID open in
// another database of the exclusive server until the test ends: a
// snapshot taken anywhere in the cluster meanwhile has an xmin at or
// before that XID.
func olderTransactionElsewhere(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, testdb.ExclusiveDatabase(t, "elsewhere"))
	if err != nil {
		t.Fatalf("connect to another database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	for _, sql := range []string{"BEGIN", "SELECT pg_current_xact_id()"} {
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatalf("another database: %s: %v", sql, err)
		}
	}
}

// backendXID is pid's own XID.
func backendXID(t *testing.T, pool *pgxpool.Pool, pid int) uint32 {
	t.Helper()
	var xid uint32
	if err := pool.QueryRow(context.Background(),
		"SELECT backend_xid FROM pg_stat_activity WHERE pid = $1", pid).Scan(&xid); err != nil {
		t.Fatalf("read pid %d's XID: %v", pid, err)
	}
	return xid
}

// requireSnapshotAtOrBefore fails unless pid's backend_xmin is at or
// before xid, both aged at one reference.
func requireSnapshotAtOrBefore(t *testing.T, pool *pgxpool.Pool, pid int, xid uint32) {
	t.Helper()
	var atOrBefore bool
	if err := pool.QueryRow(context.Background(), `SELECT age(backend_xmin) >= age($2::xid)
		FROM pg_stat_activity WHERE pid = $1`, pid, xid).Scan(&atOrBefore); err != nil {
		t.Fatalf("read pid %d's snapshot: %v", pid, err)
	}
	if !atOrBefore {
		t.Fatalf("fixture: pid %d's snapshot is younger than XID %d", pid, xid)
	}
}

// The detail is read for the reading's backend and hold only: the same
// PID with another backend start (a backend that took the PID over) is
// not the holder, nor is a holder no reading tied to an XID, and nothing
// is read into either. A read that fails is an error, never a session
// taken to be gone.
func TestFreezeHolderDetailNeedsTheReadingsBackendAndHold(t *testing.T) {
	pool := requireAutonomyDB(t)
	holderSchema(t, pool)
	bloatTestExec(t, pool, "CREATE TABLE hfx.d (id int); INSERT INTO hfx.d VALUES (1)")
	w := startWriter(t, pool, "hfx.d")
	ctx := context.Background()
	holders, err := readXminHolders(ctx, pool)
	if err != nil {
		t.Fatalf("read the holders: %v", err)
	}
	read := holderByPID(holders, w.pid)
	if read == nil {
		t.Fatalf("writer %d is not a holder: %#v", w.pid, holders)
	}
	c := NewPostgresFreezeCustodian(pool, "testdb", holderRedBuffer)
	same := *read
	if found, err := c.readSessionDetail(ctx, &same); err != nil || !found ||
		same.User == "" || !strings.Contains(same.Query, "UPDATE hfx.d") ||
		same.BackendXIDAge == nil {
		t.Fatalf("writer %d's own backend: found %v, %v, %#v; want its row", w.pid, found,
			err, same)
	}
	bare := freeze.XminBlocker{Kind: read.Kind, PID: read.PID, XminAge: read.XminAge,
		BackendStart: read.BackendStart, State: read.State}
	if found, err := c.readSessionDetail(ctx, &bare); err != nil || found || bare.User != "" {
		t.Fatalf("writer %d without the XID a reading found it at: found %v, %v, %#v; "+
			"want nothing confirmed", w.pid, found, err, bare)
	}
	stopped, stop := context.WithCancel(ctx)
	stop()
	if found, err := c.readSessionDetail(stopped, new(freeze.XminBlocker)); found ||
		!errors.Is(err, context.Canceled) {
		t.Fatalf("detail read on a canceled context = %v, %v; want context.Canceled", found, err)
	}
	for _, start := range []time.Time{read.BackendStart.Add(time.Microsecond),
		read.BackendStart.Add(-time.Microsecond)} {
		other := *read
		other.BackendStart = start
		found, err := c.readSessionDetail(ctx, &other)
		if err != nil || found || other.User != "" || other.BackendXIDAge != nil {
			t.Fatalf("PID %d started %s (the writer started %s): found %v, %v, %#v; "+
				"want no session read", w.pid, start, read.BackendStart, found, err, other)
		}
	}
}

// Scans of one custodian run at once (the worker's tick, the runway
// advisor, the specialist): each reads the session detail into its own
// copy of the reading's holder, so every scan answers from its own row
// and the shared reading stays as it was read.
func TestFreezeHolderConcurrentScansReadTheirOwnDetail(t *testing.T) {
	pool, tables, w := pinningWriter(t, pinsAll, nil)
	ctx := context.Background()
	c := NewPostgresFreezeCustodian(pool, "testdb", holderRedBuffer).WithSampleTTL(time.Hour)
	reading, err := c.Sampler().Read(ctx)
	if err != nil {
		t.Fatalf("take the reading: %v", err)
	}
	requirePinningWriter(t, reading, tables, w.pid)
	const scans = 4
	results := make([][]Proposal, scans)
	errs := make([]error, scans)
	var wg sync.WaitGroup
	for i := range scans {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = c.Scan(ctx)
		}()
	}
	wg.Wait()
	terminate := fmt.Sprintf("SELECT pg_terminate_backend(%d)", w.pid)
	for i := range scans {
		blockers := fixtureProposals(results[i], "freeze_blocker")
		if errs[i] != nil || len(blockers) != 1 || blockers[0].SQL != terminate ||
			blockers[0].Evidence["user"] == "" {
			t.Fatalf("scan %d = %#v, %v; want writer %d terminated with its own detail",
				i, blockers, errs[i], w.pid)
		}
	}
	again, err := c.Sampler().Read(ctx)
	held := holderByPID(again.Holders, w.pid)
	if err != nil || held == nil || held.User != "" || held.Query != "" ||
		held.BackendXIDAge != nil {
		t.Fatalf("the reading after the scans holds %#v (%v): want writer %d as read, "+
			"no detail written into it", held, err, w.pid)
	}
}
