package testdb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PostgreSQL 14 sends a session's counts to its statistics collector only
// as the session goes idle, and only PGSTAT_STAT_INTERVAL or more after
// its last report (pgstat.c, pgstat_report_stat); an idle session sends
// nothing (postgres.c starts no statistics timer before 15). The collector
// takes the reports as UDP datagrams on a non-blocking socket: it applies
// one session's datagrams in the order they were sent and drops any that
// arrive while its receive buffer is full.
const (
	// statsInterval14 is PostgreSQL 14's PGSTAT_STAT_INTERVAL.
	statsInterval14 = 500 * time.Millisecond
	// reportInterval14 is that interval plus a margin. After this long, the
	// session's next statement reports everything the session holds.
	reportInterval14 = statsInterval14 + 100*time.Millisecond
	// sentinelRescan is how long a sentinel scan may take to show before
	// the flush scans the sentinel again.
	sentinelRescan = time.Second
	// sentinelTimeout bounds the wait for a sentinel scan to show.
	sentinelTimeout = 30 * time.Second
	// reportAttempts bounds the reports ReportStats sends.
	reportAttempts = 3
)

// FlushStats makes the cumulative statistics conn's session has counted
// so far visible to every new reader. A session that reported less than
// the flush interval ago keeps its next counts until it is next idle
// after the interval (PostgreSQL 15+: up to 10 s later; 14: not until it
// runs another statement), so a fixed sleep is no flush, and neither is
// a poll through another session of the same pool.
//
// PostgreSQL 15+ flushes on pg_stat_force_next_flush() as the statement
// ends. PostgreSQL 14 has no such function and its collector applies a
// report asynchronously, or drops it: FlushStats waits out the interval,
// scans a fresh sentinel table and waits until the collector shows a scan
// of it. On 14, every count the session held has then been applied or
// lost for good; a caller that needs particular counts checks them and
// rebuilds what was lost (ReportStats).
func FlushStats(ctx context.Context, conn Execer) error {
	var version int
	if err := conn.QueryRow(ctx, "SELECT current_setting('server_version_num')::int").
		Scan(&version); err != nil {
		return fmt.Errorf("flush statistics: read server version: %w", err)
	}
	if version >= 150000 {
		if _, err := conn.Exec(ctx, "SELECT pg_stat_force_next_flush()"); err != nil {
			return fmt.Errorf("flush statistics: %w", err)
		}
		return nil
	}
	return flushStats14(ctx, conn)
}

// ReportStats makes conn's session report the counts its writes left
// (FlushStats) and returns once the query shown (one boolean, with args),
// run in that session, is true. A count PostgreSQL 14's collector dropped
// never arrives: if shown is still false once the report was applied or
// lost, the session runs rebuild, which writes the counts again, and
// reports anew, reportAttempts reports in all. rebuild must only rebuild
// a test's precondition, never run the behaviour the test measures.
func ReportStats(ctx context.Context, conn Execer, shown, rebuild string,
	args ...any) error {
	for attempt := 1; ; attempt++ {
		if err := FlushStats(ctx, conn); err != nil {
			return err
		}
		var ok bool
		if err := conn.QueryRow(ctx, shown, args...).Scan(&ok); err != nil {
			return fmt.Errorf("report statistics: %w", err)
		}
		if ok {
			return nil
		}
		if attempt == reportAttempts {
			return fmt.Errorf("report statistics: still not shown after %d reports: %s",
				attempt, shown)
		}
		if _, err := conn.Exec(ctx, rebuild); err != nil {
			return fmt.Errorf("report statistics: rebuild: %w", err)
		}
	}
}

// flushStats14 flushes one PostgreSQL 14 session. It creates a fresh
// sentinel table, waits out the report interval and scans the sentinel,
// so the report sent as the session goes idle carries everything the
// session holds, the sentinel scan after the session's earlier counts.
// It then waits until a scan shows.
func flushStats14(ctx context.Context, conn Execer) error {
	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		return fmt.Errorf("flush statistics: sentinel name: %w", err)
	}
	sentinel := pgx.Identifier{"public", "testdb_flush_" + hex.EncodeToString(suffix)}.
		Sanitize()
	if _, err := conn.Exec(ctx, "CREATE TABLE "+sentinel+" (x int)"); err != nil {
		return fmt.Errorf("flush statistics: create sentinel: %w", err)
	}
	defer func() { _, _ = conn.Exec(context.Background(), "DROP TABLE IF EXISTS "+sentinel) }()
	if err := scanAfterInterval(ctx, conn, sentinel); err != nil {
		return err
	}
	return awaitScan(ctx, conn, sentinel, sentinelTimeout)
}

// scanAfterInterval waits out the report interval, then scans sentinel, so
// the session sends a report containing the scan as it goes idle.
func scanAfterInterval(ctx context.Context, conn Execer, sentinel string) error {
	if err := sleepCtx(ctx, reportInterval14); err != nil {
		return fmt.Errorf("flush statistics: %w", err)
	}
	if _, err := conn.Exec(ctx, "SELECT count(*) FROM "+sentinel); err != nil {
		return fmt.Errorf("flush statistics: scan sentinel: %w", err)
	}
	return nil
}

// awaitScan waits until a fresh read of the statistics shows a scan of
// sentinel. If no scan has shown within sentinelRescan, its datagram may
// have been dropped, and then it never shows, so awaitScan scans the
// sentinel again: each scan goes out in a fresh report. The collector
// applies a session's datagrams in order, so the first scan to show
// proves that every report the session sent before it was applied or
// lost. awaitScan gives up after timeout, so a collector that applies
// nothing still fails.
func awaitScan(ctx context.Context, conn Execer, sentinel string,
	timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		for rescan := time.Now().Add(sentinelRescan); time.Now().Before(rescan); {
			scans, err := sentinelScans(ctx, conn, sentinel)
			if err != nil || scans > 0 {
				return err
			}
			if err := sleepCtx(ctx, 50*time.Millisecond); err != nil {
				return fmt.Errorf("flush statistics: %w", err)
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("flush statistics: no scan of %s showed in %s", sentinel, timeout)
		}
		if err := scanAfterInterval(ctx, conn, sentinel); err != nil {
			return err
		}
	}
}

// sentinelScans is the number of sentinel scans that a fresh read of the
// statistics shows.
func sentinelScans(ctx context.Context, conn Execer, sentinel string) (int64, error) {
	if _, err := conn.Exec(ctx, "SELECT pg_stat_clear_snapshot()"); err != nil {
		return 0, fmt.Errorf("flush statistics: %w", err)
	}
	var scans int64
	if err := conn.QueryRow(ctx, "SELECT COALESCE(pg_stat_get_numscans($1::regclass), 0)",
		sentinel).Scan(&scans); err != nil {
		return 0, fmt.Errorf("flush statistics: read sentinel: %w", err)
	}
	return scans, nil
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// FlushIdleSessions runs FlushStats on every idle session of pool, so
// counts its sessions still hold are not reported later, inside a
// window a test measures. It holds the sessions until it is done and
// gives every one back even when a flush fails, so the pool's Close
// cannot hang.
func FlushIdleSessions(ctx context.Context, pool *pgxpool.Pool) error {
	conns := pool.AcquireAllIdle(ctx)
	defer func() {
		for _, c := range conns {
			c.Release()
		}
	}()
	for _, conn := range conns {
		if err := FlushStats(ctx, conn); err != nil {
			return err
		}
	}
	return nil
}
