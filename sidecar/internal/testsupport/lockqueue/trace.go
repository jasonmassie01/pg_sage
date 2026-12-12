package lockqueue

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// A Tracer runs a reader of the lock state as one statement and can hold
// it at one of its reads while the test changes the lock state, for tests
// of the order of the reads inside one statement (activity-lock races):
// a statement's activity is one snapshot, taken at its first read, while
// pg_locks and pg_blocking_pids() are read live, so a change between two
// reads shows only in the later one. Instrument rewrites the SQL to call
// wrappers in place of pg_blocking_pids() and pg_stat_clear_snapshot():
// each does what it replaces, the pg_blocking_pids() wrapper records the
// pid it reads for, and either can hold the statement on an advisory lock
// the Tracer holds.
type Tracer struct {
	dsn   string
	admin *pgx.Conn
}

// Point is where Run holds a statement.
type Point string

const (
	// NoHold runs the statement through.
	NoHold Point = ""
	// AtBlockingPids holds a statement at its first pg_blocking_pids()
	// call, before that call reads the lock state.
	AtBlockingPids Point = "blocking_pids"
	// AtClear holds it at pg_stat_clear_snapshot(), before the clear.
	AtClear Point = "clear"
)

// holdKey is the advisory lock a held statement waits for; advisory locks
// belong to one database, and each test process has its own.
const holdKey = 7340017

// tracerFunctions are the wrappers. lockqueue_hold waits for holdKey at
// the session's lockqueue.hold_at point, once per transaction.
var tracerFunctions = []string{`CREATE OR REPLACE FUNCTION public.lockqueue_hold(point text)
RETURNS void LANGUAGE plpgsql AS $$
BEGIN
    IF pg_catalog.current_setting('lockqueue.hold_at', true) = point
       AND COALESCE(pg_catalog.current_setting('lockqueue.held', true), '') = '' THEN
        PERFORM pg_catalog.set_config('lockqueue.held', 'on', true);
        PERFORM pg_catalog.pg_advisory_xact_lock_shared(` + strconv.Itoa(holdKey) + `);
    END IF;
END $$`, `CREATE OR REPLACE FUNCTION public.lockqueue_blocking_pids(pid integer)
RETURNS integer[] LANGUAGE plpgsql COST 1 AS $$
BEGIN
    PERFORM public.lockqueue_hold('blocking_pids');
    RAISE NOTICE 'lockqueue_blocking_pids %', pid;
    RETURN pg_catalog.pg_blocking_pids(pid);
END $$`, `CREATE OR REPLACE FUNCTION public.lockqueue_stat_clear_snapshot()
RETURNS void LANGUAGE plpgsql AS $$
BEGIN
    PERFORM public.lockqueue_hold('clear');
    PERFORM pg_catalog.pg_stat_clear_snapshot();
END $$`}

var (
	blockingPidsCall = regexp.MustCompile(`\b(?:pg_catalog\.)?pg_blocking_pids\(`)
	clearCall        = regexp.MustCompile(`\b(?:pg_catalog\.)?pg_stat_clear_snapshot\(\)`)
)

// NewTracer installs the wrappers in dsn's database; they are dropped
// when the test ends.
func NewTracer(t testing.TB, dsn string) *Tracer {
	t.Helper()
	admin := connect(t, dsn)
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	for _, sql := range tracerFunctions {
		mustExec(t, admin, sql)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), `DROP FUNCTION IF EXISTS
			public.lockqueue_blocking_pids(integer), public.lockqueue_stat_clear_snapshot(),
			public.lockqueue_hold(text)`)
	})
	return &Tracer{dsn: dsn, admin: admin}
}

// Instrument returns sql calling the wrappers in place of
// pg_blocking_pids() and pg_stat_clear_snapshot(). It fails t when sql
// calls neither: there would be nothing to trace.
func Instrument(t testing.TB, sql string) string {
	t.Helper()
	if !blockingPidsCall.MatchString(sql) && !clearCall.MatchString(sql) {
		t.Fatalf("lockqueue: the SQL calls neither pg_blocking_pids() nor "+
			"pg_stat_clear_snapshot(): %.120s", sql)
	}
	sql = blockingPidsCall.ReplaceAllString(sql, "public.lockqueue_blocking_pids(")
	return clearCall.ReplaceAllString(sql, "public.lockqueue_stat_clear_snapshot()")
}

// heldSQL reports a session waiting for an advisory lock: a held statement.
const heldSQL = `SELECT EXISTS (SELECT 1 FROM pg_locks
	WHERE pid = $1 AND locktype = 'advisory' AND NOT granted)`

// Run runs query on a session of its own and returns the pids its
// instrumented pg_blocking_pids() calls read for, in order. With a Point
// other than NoHold it holds the statement there, runs during while the
// statement waits, then lets it go on; it fails t when the statement ends
// without reaching the point. query runs on another goroutine, so it
// reports failure by its error, never through t.
func (tr *Tracer) Run(t testing.TB, at Point, during func(),
	query func(context.Context, *pgx.Conn) error) []int {
	t.Helper()
	conn, calls := tr.session(t, at)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if at == NoHold {
		if err := query(ctx, conn); err != nil {
			t.Fatalf("lockqueue: traced statement: %v", err)
		}
		return calls.pids()
	}
	held := true
	mustExec(t, tr.admin, "SELECT pg_advisory_lock("+strconv.Itoa(holdKey)+")")
	release := func() {
		if held {
			held = false
			mustExec(t, tr.admin, "SELECT pg_advisory_unlock("+strconv.Itoa(holdKey)+")")
		}
	}
	defer release()
	errc, finished := make(chan error, 1), make(chan struct{})
	go func() { errc <- query(ctx, conn); close(finished) }()
	t.Cleanup(func() { cancel(); <-finished })
	tr.awaitHeld(t, conn, at, finished, errc)
	during()
	release()
	if err := <-errc; err != nil {
		t.Fatalf("lockqueue: traced statement held at %s: %v", at, err)
	}
	return calls.pids()
}

// awaitHeld returns once the statement on conn waits at its point.
func (tr *Tracer) awaitHeld(t testing.TB, conn *pgx.Conn, at Point,
	finished chan struct{}, errc chan error) {
	t.Helper()
	pid := int(conn.PgConn().PID())
	for deadline := time.Now().Add(10 * time.Second); ; {
		var held bool
		if err := tr.admin.QueryRow(context.Background(), heldSQL, pid).
			Scan(&held); err != nil {
			t.Fatalf("lockqueue: await the hold of pid %d: %v", pid, err)
		}
		if held {
			return
		}
		select {
		case <-finished:
			t.Fatalf("lockqueue: the statement ended (%v) without reaching %s", <-errc, at)
		case <-time.After(20 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatalf("lockqueue: the statement did not reach %s within 10s", at)
		}
	}
}

// session is a connection whose statements hold at `at`, recording the
// pids the instrumented pg_blocking_pids() calls read for; it is closed
// when the test ends.
func (tr *Tracer) session(t testing.TB, at Point) (*pgx.Conn, *callLog) {
	t.Helper()
	cfg, err := pgx.ParseConfig(tr.dsn)
	if err != nil {
		t.Fatalf("lockqueue: parse DSN: %v", err)
	}
	cfg.RuntimeParams["application_name"] = AppName
	cfg.RuntimeParams["lockqueue.hold_at"] = string(at)
	cfg.RuntimeParams["client_min_messages"] = "notice"
	calls := &callLog{}
	cfg.OnNotice = func(_ *pgconn.PgConn, n *pgconn.Notice) { calls.note(n.Message) }
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("lockqueue: connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn, calls
}

// callLog is the pids of the notices lockqueue_blocking_pids raises.
type callLog struct {
	mu   sync.Mutex
	list []int
}

func (c *callLog) note(msg string) {
	pid, ok := strings.CutPrefix(msg, "lockqueue_blocking_pids ")
	if n, err := strconv.Atoi(pid); ok && err == nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.list = append(c.list, n)
	}
}

func (c *callLog) pids() []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]int(nil), c.list...)
}
