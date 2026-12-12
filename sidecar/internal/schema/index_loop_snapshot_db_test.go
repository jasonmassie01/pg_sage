package schema

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/testdb"
)

// race-3 on a real server. A migration step runs in one transaction, and
// PostgreSQL reads every session's activity, pg_stat_progress_create_index
// included, once per transaction, at the first read: the checked index
// loop's first INVALID index fixed the builds every later check of that
// step saw. Each test pauses the released ddlDecisionLedger step right
// after that first check (a session holds ACCESS SHARE on sage.decision,
// so the step waits to drop the INVALID idx_decision_created), changes a
// build of idx_verification_decision, a later index of the same loop, and
// lets the step go on. The step runs as Bootstrap runs it
// (runMigrationStep: one transaction), on a session whose lock_timeout
// outlasts the pause: the bootstrap's 2 s would end a long pause with a
// retry in a new transaction, which on a slow runner only hides the
// stale read. The build is the background builder's statement
// (concurrentIndexSQL) on a session without the builder's 2 s
// lock_timeout, as an operator's build by hand runs, so its waits (for a
// writer, for the step's snapshot) outlast the pause too.

// loopFirst and loopLater are two indexes of ddlDecisionLedger's loop, in
// loop order, on different tables.
const (
	loopFirst = "idx_decision_created"
	loopLater = "idx_verification_decision"
)

// loopSession is a connection of its own (outside the pool, so closing the
// pool never waits for it) running one statement in the background.
type loopSession struct {
	conn    *pgx.Conn
	pid     int
	done    chan error
	started bool
	over    bool
	err     error
}

// openLoopSession connects, applies settings and reads the backend pid;
// the session is closed when the test ends.
func openLoopSession(t *testing.T, pool *pgxpool.Pool, settings string) *loopSession {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	s := &loopSession{conn: conn, done: make(chan error, 1)}
	t.Cleanup(func() { s.close(t, pool) })
	if settings != "" {
		if _, err := conn.Exec(ctx, settings); err != nil {
			t.Fatalf("%s: %v", settings, err)
		}
	}
	if err := conn.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&s.pid); err != nil {
		t.Fatalf("read the backend pid: %v", err)
	}
	return s
}

func (s *loopSession) start(run func(context.Context, *pgx.Conn) error) {
	s.started = true
	go func() { s.done <- run(context.Background(), s.conn) }()
}

// wait returns the statement's error; it fails the test after 30 s.
func (s *loopSession) wait(t *testing.T) error {
	t.Helper()
	if !s.over {
		select {
		case s.err = <-s.done:
			s.over = true
		case <-time.After(30 * time.Second):
			t.Fatalf("session %d did not finish within 30 s", s.pid)
		}
	}
	return s.err
}

// close cancels a statement still running, then closes the connection; a
// session that does not stop is left to the database drop (WITH FORCE).
func (s *loopSession) close(t *testing.T, pool *pgxpool.Pool) {
	if s.started && !s.over {
		_, _ = pool.Exec(context.Background(), "SELECT pg_cancel_backend($1)", s.pid)
		select {
		case s.err = <-s.done:
			s.over = true
		case <-time.After(10 * time.Second):
			t.Logf("session %d still running at cleanup", s.pid)
			return
		}
	}
	_ = s.conn.Close(context.Background())
}

func ledgerIndexNamed(t *testing.T, name string) ledgerIndex {
	t.Helper()
	for _, idx := range ledgerIndexes {
		if idx.name == name {
			return idx
		}
	}
	t.Fatalf("ledgerIndexes has no %s", name)
	return ledgerIndex{}
}

// releasedStep is the named step as migrationSteps lists it (its pinned SQL).
func releasedStep(t *testing.T, name string) migrationStep {
	t.Helper()
	for _, step := range migrationSteps() {
		if step.name == name {
			return step
		}
	}
	t.Fatalf("migrationSteps has no %s", name)
	return migrationStep{}
}

// failedBuild leaves idx INVALID with no build working on it, as a failed
// or cancelled CREATE INDEX CONCURRENTLY does: the build creates the index,
// then gives up (lock_timeout) waiting for a writer that stays open.
func failedBuild(t *testing.T, pool *pgxpool.Pool, idx ledgerIndex) {
	t.Helper()
	mustExec(t, pool, "DROP INDEX IF EXISTS sage."+idx.name)
	writer := holdLock(t, pool, "LOCK TABLE sage."+idx.table+" IN ROW EXCLUSIVE MODE")
	build := openLoopSession(t, pool, "SET lock_timeout = '100ms'")
	_, err := build.conn.Exec(context.Background(), concurrentIndexSQL(idx))
	writer()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != sqlLockNotAvailable {
		t.Fatalf("build of sage.%s behind a writer: %v, want lock_timeout (55P03)",
			idx.name, err)
	}
	if exists, valid := indexValid(t, pool, idx.name); !exists || valid {
		t.Fatalf("after the failed build: sage.%s exists %v valid %v, want INVALID",
			idx.name, exists, valid)
	}
}

// startLedgerStep runs the released ddlDecisionLedger step as Bootstrap
// does, on its own session.
func startLedgerStep(t *testing.T, pool *pgxpool.Pool) *loopSession {
	t.Helper()
	step := releasedStep(t, "ddlDecisionLedger")
	s := openLoopSession(t, pool, "SET lock_timeout = '1min'")
	s.start(func(ctx context.Context, conn *pgx.Conn) error {
		_, err := runMigrationStep(ctx, conn, step)
		return err
	})
	return s
}

// startBuild runs the background builder's CREATE INDEX CONCURRENTLY of
// idx on s, a session opened beforehand (connecting takes no time from
// the step's budget while the step waits).
func startBuild(s *loopSession, idx ledgerIndex) {
	s.start(func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, concurrentIndexSQL(idx))
		return err
	})
}

// waitsOnTable is true once pid waits for a lock on sage.table.
func waitsOnTable(pid int, table string) string {
	return fmt.Sprintf(`SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_locks
		WHERE pid = %d AND NOT granted AND relation = to_regclass('sage.%s'))`, pid, table)
}

// blockedBy is true once waiter waits for a lock holder holds.
func blockedBy(waiter, holder int) string {
	return fmt.Sprintf("SELECT %d = ANY (pg_catalog.pg_blocking_pids(%d))", holder, waiter)
}

// buildWaiting is true once pid's build of sage.name has created the
// index and waits for a lock.
func buildWaiting(pid int, name string) string {
	return fmt.Sprintf(`SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_stat_progress_create_index
		WHERE pid = %d AND index_relid = to_regclass('sage.%s'))
	   AND cardinality(pg_catalog.pg_blocking_pids(%d)) > 0`, pid, name, pid)
}

func wantValid(t *testing.T, pool *pgxpool.Pool, name, when string) {
	t.Helper()
	if exists, valid := indexValid(t, pool, name); !exists || !valid {
		t.Fatalf("%s: sage.%s exists %v valid %v, want VALID", when, name, exists, valid)
	}
}

// Concurrency (race-3): a build that starts after the step's first
// INVALID-index check is still running when the loop reaches its index;
// the loop must leave the index to the build. Before the fix that check
// read the activity of the first check, saw no build and dropped the
// index: the drop waits for the build's lock while the build waits for
// the step's older snapshot, and the deadlock detector ends one of them,
// failing the boot (40P01) or killing the build, whose index the step
// then rebuilds inline under a SHARE lock.
func TestLedgerIndexLoop_LeavesABuildThatStartedDuringTheStep(t *testing.T) {
	pool := freshSchemaPool(t, "loop_snapshot_started")
	first, later := ledgerIndexNamed(t, loopFirst), ledgerIndexNamed(t, loopLater)
	failedBuild(t, pool, first)
	mustExec(t, pool, "DROP INDEX sage."+later.name)
	build := openLoopSession(t, pool, "")
	pause := holdLock(t, pool, "LOCK TABLE sage."+first.table+" IN ACCESS SHARE MODE")
	step := startLedgerStep(t, pool)
	waitFor(t, pool, waitsOnTable(step.pid, first.table)) // checked first, waits to drop it
	startBuild(build, later)
	waitFor(t, pool, blockedBy(build.pid, step.pid)) // built, waits for the step's snapshot
	built := indexOID(t, context.Background(), pool, later.name)
	pause()
	stepErr, buildErr := step.wait(t), build.wait(t)
	if stepErr != nil {
		t.Fatalf("the step failed while a build of sage.%s ran: %v (it dropped the "+
			"index under the build: its check saw the activity of the step's first "+
			"check)", later.name, stepErr)
	}
	if buildErr != nil {
		t.Fatalf("the build of sage.%s failed: %v (the step dropped the index under it)",
			later.name, buildErr)
	}
	if oid := indexOID(t, context.Background(), pool, later.name); oid != built {
		t.Fatalf("sage.%s was replaced (oid %d -> %d), want the build's index kept",
			later.name, built, oid)
	}
	wantValid(t, pool, later.name, "after the build")
	wantValid(t, pool, first.name, "after the step")
}

// Concurrency (race-3): a build that was running at the step's first
// INVALID-index check and was cancelled before the loop reached its index
// leaves an INVALID index no build works on; the loop must rebuild it.
// Before the fix the loop still saw the build of the first check and kept
// the INVALID index: the step succeeded and left it INVALID.
func TestLedgerIndexLoop_RebuildsAnIndexWhoseBuildEndedDuringTheStep(t *testing.T) {
	pool := freshSchemaPool(t, "loop_snapshot_ended")
	first, later := ledgerIndexNamed(t, loopFirst), ledgerIndexNamed(t, loopLater)
	failedBuild(t, pool, first)
	mustExec(t, pool, "DROP INDEX sage."+later.name)
	writer := holdLock(t, pool, "LOCK TABLE sage."+later.table+" IN ROW EXCLUSIVE MODE")
	build := openLoopSession(t, pool, "")
	startBuild(build, later)
	waitFor(t, pool, buildWaiting(build.pid, later.name)) // INVALID, waits for the writer
	pause := holdLock(t, pool, "LOCK TABLE sage."+first.table+" IN ACCESS SHARE MODE")
	step := startLedgerStep(t, pool)
	waitFor(t, pool, waitsOnTable(step.pid, first.table)) // checked first, waits to drop it
	mustExec(t, pool, "SELECT pg_cancel_backend($1)", build.pid)
	var pgErr *pgconn.PgError
	if err := build.wait(t); !errors.As(err, &pgErr) || pgErr.Code != "57014" {
		t.Fatalf("the cancelled build of sage.%s: %v, want query_canceled (57014)",
			later.name, err)
	}
	writer()
	if exists, valid := indexValid(t, pool, later.name); !exists || valid {
		t.Fatalf("after the cancel: sage.%s exists %v valid %v, want INVALID",
			later.name, exists, valid)
	}
	pause()
	if err := step.wait(t); err != nil {
		t.Fatalf("the step: %v", err)
	}
	if exists, valid := indexValid(t, pool, later.name); !exists || !valid {
		t.Fatalf("after the step: sage.%s exists %v valid %v, want it rebuilt VALID: its "+
			"build ended before the loop reached it, and the loop kept the INVALID index "+
			"(it saw the build the step's first check saw)", later.name, exists, valid)
	}
	wantValid(t, pool, first.name, "after the step")
}

// Managed providers (race-3): the clear the runner adds before each build
// check needs no grant. PostgreSQL grants EXECUTE on
// pg_stat_clear_snapshot() to PUBLIC, so the sidecar's role runs it
// without superuser or pg_monitor on every provider, as it already does
// for the executor's build gate (executor/concurrent_build.go).
func TestLedgerIndexLoop_SnapshotClearIsGrantedToPublic(t *testing.T) {
	var granted bool
	if err := testdb.Pool(t).QueryRow(context.Background(),
		`SELECT pg_catalog.has_function_privilege('public',
			'pg_catalog.pg_stat_clear_snapshot()', 'EXECUTE')`).Scan(&granted); err != nil {
		t.Fatalf("read the EXECUTE privilege of pg_stat_clear_snapshot(): %v", err)
	}
	if !granted {
		t.Fatal("PUBLIC may not EXECUTE pg_stat_clear_snapshot(): a sidecar role " +
			"without superuser could not run the checked index loop")
	}
}

// A hardened server (race-3 review): an operator may REVOKE EXECUTE on
// pg_stat_clear_snapshot() FROM PUBLIC. The guarded clear must then let
// the step run as released instead of failing every boot. Everything runs
// in one transaction that is rolled back, so the shared server keeps its
// grant and no role is left behind.
func TestLedgerIndexLoop_RevokedSnapshotClearDoesNotFailTheStep(t *testing.T) {
	ctx := context.Background()
	tx, err := testdb.Pool(t).Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, sql := range []string{
		`REVOKE EXECUTE ON FUNCTION pg_catalog.pg_stat_clear_snapshot() FROM PUBLIC`,
		`CREATE ROLE race3_hardened NOLOGIN`,
		`SET LOCAL ROLE race3_hardened`,
	} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	if _, err := tx.Exec(ctx, `SAVEPOINT bare`); err != nil {
		t.Fatalf("savepoint: %v", err)
	}
	_, err = tx.Exec(ctx, `SELECT pg_catalog.pg_stat_clear_snapshot()`)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("an unguarded clear by the role gave %v, want 42501: "+
			"the revoke did not hold", err)
	}
	if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT bare`); err != nil {
		t.Fatalf("rollback to savepoint: %v", err)
	}
	block := "DO $$ BEGIN" + freshBuildCheck + "\nEND $$"
	if _, err := tx.Exec(ctx, block); err != nil {
		t.Fatalf("the guarded clear failed for a role without EXECUTE: %v", err)
	}
}
