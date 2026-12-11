package testdb

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// No concurrent-access test: FlushStats acts on the one session it is
// given and keeps no state.

func flushConn(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// A session that reported its statistics less than the flush interval
// ago (1 s on PostgreSQL 15+, 500 ms on 14) holds its next counts until
// it is idle again after the interval; FlushStats makes them visible to
// any new reader at once.
func TestFlushStatsMakesPendingCountsVisible(t *testing.T) {
	dsn := CreateDatabase(t, "flush")
	ctx := context.Background()
	writer := flushConn(t, dsn)
	if _, err := writer.Exec(ctx, `CREATE TABLE public.flushed (id int)
		WITH (autovacuum_enabled = off)`); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)      // the writer's next idle report is due
	for _, sql := range []string{"SELECT 1", // reports, restarting the interval
		"INSERT INTO public.flushed SELECT generate_series(1, 1000)"} {
		if _, err := writer.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	if err := FlushStats(ctx, writer); err != nil {
		t.Fatalf("FlushStats: %v", err)
	}
	var inserted int64
	if err := flushConn(t, dsn).QueryRow(ctx, `SELECT n_tup_ins FROM pg_stat_user_tables
		WHERE relid = 'public.flushed'::regclass`).Scan(&inserted); err != nil {
		t.Fatalf("read n_tup_ins: %v", err)
	}
	if inserted != 1000 {
		t.Fatalf("n_tup_ins = %d right after FlushStats, want 1000", inserted)
	}
}

func TestFlushStatsWithNothingPendingReturns(t *testing.T) {
	conn := flushConn(t, CreateDatabase(t, "flush_idle"))
	if err := FlushStats(context.Background(), conn); err != nil {
		t.Fatalf("FlushStats on an idle session: %v", err)
	}
}

func TestFlushStatsStopsOnACancelledContext(t *testing.T) {
	conn := flushConn(t, CreateDatabase(t, "flush_cancel"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := FlushStats(ctx, conn); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
}

func TestFlushStatsReportsAClosedSession(t *testing.T) {
	conn := flushConn(t, CreateDatabase(t, "flush_closed"))
	_ = conn.Close(context.Background())
	err := FlushStats(context.Background(), conn)
	if err == nil {
		t.Fatal("FlushStats on a closed session succeeded")
	}
}

// Every idle session of the pool reports what it holds.
func TestFlushIdleSessionsFlushesEveryIdleSession(t *testing.T) {
	dsn := CreateDatabase(t, "flush_pool")
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `CREATE TABLE public.flushed (id int)
		WITH (autovacuum_enabled = off)`); err != nil {
		t.Fatal(err)
	}
	writers := []*pgxpool.Conn{}
	for range 2 {
		c, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		writers = append(writers, c)
	}
	time.Sleep(1100 * time.Millisecond) // each writer's next idle report is due
	for _, w := range writers {
		for _, sql := range []string{"SELECT 1",
			"INSERT INTO public.flushed SELECT generate_series(1, 500)"} {
			if _, err := w.Exec(ctx, sql); err != nil {
				t.Fatalf("%s: %v", sql, err)
			}
		}
		w.Release()
	}
	if err := FlushIdleSessions(ctx, pool); err != nil {
		t.Fatalf("FlushIdleSessions: %v", err)
	}
	var inserted int64
	if err := flushConn(t, dsn).QueryRow(ctx, `SELECT n_tup_ins FROM pg_stat_user_tables
		WHERE relid = 'public.flushed'::regclass`).Scan(&inserted); err != nil {
		t.Fatalf("read n_tup_ins: %v", err)
	}
	if inserted != 1000 {
		t.Fatalf("n_tup_ins = %d right after FlushIdleSessions, want 1000", inserted)
	}
}

// flushPool is a pool on a fresh database, closed when the test ends.
func flushPool(t *testing.T, label string) (*pgxpool.Pool, context.Context) {
	t.Helper()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, CreateDatabase(t, label))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool, ctx
}

// holdSession holds one pool session for the test.
func holdSession(t *testing.T, ctx context.Context, pool *pgxpool.Pool) *pgxpool.Conn {
	t.Helper()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	t.Cleanup(conn.Release)
	return conn
}

// A scan that never reached the statistics, such as one in a datagram the
// PostgreSQL 14 collector dropped, leaves nothing visible and nothing
// pending. A sentinel that was never scanned is in the same state.
// awaitScan must scan it again and return only once that scan is visible
// to any new reader. Waiting on the first scan alone fails after 30 s.
func TestAwaitScanScansAgainWhenNoScanShows(t *testing.T) {
	pool, ctx := flushPool(t, "flush_lost")
	sentinel := pgx.Identifier{"public", "lost_scan"}.Sanitize()
	if _, err := pool.Exec(ctx, "CREATE TABLE "+sentinel+" (x int)"); err != nil {
		t.Fatal(err)
	}
	conn := holdSession(t, ctx, pool)
	if before, err := sentinelScans(ctx, conn, sentinel); err != nil || before != 0 {
		t.Fatalf("scans before awaitScan = %d (%v), want 0", before, err)
	}
	if err := awaitScan(ctx, conn, sentinel, sentinelTimeout); err != nil {
		t.Fatalf("awaitScan: %v", err)
	}
	var scans int64
	if err := pool.QueryRow(ctx, "SELECT COALESCE(pg_stat_get_numscans($1::regclass), 0)",
		sentinel).Scan(&scans); err != nil || scans < 1 {
		t.Fatalf("a new reader sees %d scans (%v) after awaitScan, want at least 1",
			scans, err)
	}
}

// A view counts no scans, like a collector that applies nothing.
// awaitScan must fail at its timeout and name the sentinel, not wait on.
func TestAwaitScanFailsWhenNoScanEverShows(t *testing.T) {
	pool, ctx := flushPool(t, "flush_noscan")
	view := pgx.Identifier{"public", "no_scans"}.Sanitize()
	if _, err := pool.Exec(ctx, "CREATE VIEW "+view+" AS SELECT 1 AS x"); err != nil {
		t.Fatal(err)
	}
	conn := holdSession(t, ctx, pool)
	started := time.Now()
	err := awaitScan(ctx, conn, view, 2*time.Second)
	if err == nil || !strings.Contains(err.Error(), "no scan of "+view+" showed in 2s") {
		t.Fatalf("awaitScan on a view: %v", err)
	}
	if elapsed := time.Since(started); elapsed < 2*time.Second {
		t.Fatalf("gave up after %s, before the 2s timeout", elapsed)
	}
}

// A failed flush stops at once with the context's error and gives every
// session it took back to the pool, so the pool's Close cannot hang.
func TestFlushIdleSessionsStopsOnACancelledContextAndReleasesSessions(t *testing.T) {
	pool, ctx := flushPool(t, "flush_release")
	a, b := holdSession(t, ctx, pool), holdSession(t, ctx, pool)
	for _, c := range []*pgxpool.Conn{a, b} {
		if _, err := c.Exec(ctx, "SELECT 1"); err != nil {
			t.Fatalf("select: %v", err)
		}
	}
	a.Release()
	b.Release()
	idle := pool.Stat().IdleConns()
	if idle < 2 {
		t.Fatalf("%d idle sessions, want at least 2", idle)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := FlushIdleSessions(cancelled, pool); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if st := pool.Stat(); st.AcquiredConns() != 0 || st.IdleConns() != idle {
		t.Fatalf("after the failed flush: %d acquired, %d idle; want 0 and %d",
			st.AcquiredConns(), st.IdleConns(), idle)
	}
}

// reportFixture holds a session that created public.reported (and an
// empty public.rebuilds, one row per rebuild) and wrote rows to
// public.reported.
func reportFixture(t *testing.T, label string, rows int) (*pgxpool.Conn, context.Context) {
	t.Helper()
	pool, ctx := flushPool(t, label)
	conn := holdSession(t, ctx, pool)
	for _, sql := range []string{
		"CREATE TABLE public.reported (id int) WITH (autovacuum_enabled = off)",
		"CREATE TABLE public.rebuilds (id int)",
		fmt.Sprintf("INSERT INTO public.reported SELECT generate_series(1, %d)", rows),
	} {
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	return conn, ctx
}

const (
	insertedAtLeast = `SELECT COALESCE(pg_stat_get_tuples_inserted(
		'public.reported'::regclass), 0) >= $1`
	rebuildRows = "INSERT INTO public.reported SELECT generate_series(1, 500); " +
		"INSERT INTO public.rebuilds VALUES (1)"
)

func rebuildCount(t *testing.T, ctx context.Context, conn *pgxpool.Conn) int64 {
	t.Helper()
	var n int64
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM public.rebuilds").Scan(&n); err != nil {
		t.Fatalf("count rebuilds: %v", err)
	}
	return n
}

// Counts the report carried are shown at once: nothing is rebuilt.
func TestReportStatsShownAtOnceRebuildsNothing(t *testing.T) {
	conn, ctx := reportFixture(t, "report_once", 1000)
	if err := ReportStats(ctx, conn, insertedAtLeast, rebuildRows, 1000); err != nil {
		t.Fatalf("ReportStats: %v", err)
	}
	if n := rebuildCount(t, ctx, conn); n != 0 {
		t.Fatalf("%d rebuilds, want none", n)
	}
}

// Counts that are missing once the report was applied or lost, as after a
// datagram the PostgreSQL 14 collector dropped, are written again: here
// the first report cannot show 1500 inserts, so one rebuild must run and
// a fresh reader must then see them.
func TestReportStatsRebuildsMissingCounts(t *testing.T) {
	conn, ctx := reportFixture(t, "report_rebuild", 1000)
	if err := ReportStats(ctx, conn, insertedAtLeast, rebuildRows, 1500); err != nil {
		t.Fatalf("ReportStats: %v", err)
	}
	if n := rebuildCount(t, ctx, conn); n != 1 {
		t.Fatalf("%d rebuilds, want 1", n)
	}
	var inserted int64
	if err := flushConn(t, conn.Conn().Config().ConnString()).QueryRow(ctx,
		`SELECT n_tup_ins FROM pg_stat_user_tables WHERE relid = 'public.reported'::regclass`,
	).Scan(&inserted); err != nil || inserted != 1500 {
		t.Fatalf("a new reader sees n_tup_ins = %d (%v), want 1500", inserted, err)
	}
}

// Counts that never show fail after reportAttempts reports, naming the
// query, with a rebuild between each two reports.
func TestReportStatsFailsWhenNeverShown(t *testing.T) {
	conn, ctx := reportFixture(t, "report_never", 10)
	err := ReportStats(ctx, conn, insertedAtLeast, rebuildRows, 1_000_000)
	if err == nil || !strings.Contains(err.Error(), "after 3 reports") ||
		!strings.Contains(err.Error(), "pg_stat_get_tuples_inserted") {
		t.Fatalf("ReportStats = %v, want a failure after 3 reports naming the query", err)
	}
	if n := rebuildCount(t, ctx, conn); n != reportAttempts-1 {
		t.Fatalf("%d rebuilds, want %d", n, reportAttempts-1)
	}
}

// A shown query that fails, or a rebuild that fails, is returned at once.
func TestReportStatsReturnsQueryAndRebuildErrors(t *testing.T) {
	conn, ctx := reportFixture(t, "report_errors", 10)
	err := ReportStats(ctx, conn, "SELECT no_such_column FROM public.reported", rebuildRows)
	if err == nil || !strings.Contains(err.Error(), "no_such_column") {
		t.Fatalf("ReportStats with a broken query = %v, want its error", err)
	}
	err = ReportStats(ctx, conn, insertedAtLeast, "INSERT INTO public.missing VALUES (1)",
		1_000_000)
	if err == nil || !strings.Contains(err.Error(), "rebuild") ||
		!strings.Contains(err.Error(), "missing") {
		t.Fatalf("ReportStats with a broken rebuild = %v, want the rebuild's error", err)
	}
}
