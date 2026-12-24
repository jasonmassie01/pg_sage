package srebench

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/testdb"
)

// These tests reset the cluster's WAL statistics, so they hold the
// exclusive test server (ci-13).

const rebaseReason = "resets the cluster's WAL statistics"

func exclusiveEnv(t *testing.T) (context.Context, *Env, string) {
	t.Helper()
	return isolatedBenchEnv(t, rebaseReason)
}

func isolatedBenchEnv(t *testing.T, reason string) (context.Context, *Env, string) {
	t.Helper()
	testdb.SkipUnlessLive(t)
	dsn := testdb.Exclusive(t, reason)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	e := NewEnv(ctx, t, dsn)
	t.Cleanup(func() { _ = truncateWAL(context.Background(), e) })
	return ctx, e, dsn
}

func walStatsReset(t *testing.T, ctx context.Context, e *Env) time.Time {
	t.Helper()
	var at time.Time
	if err := e.Pool.QueryRow(ctx, `SELECT stats_reset FROM pg_catalog.pg_stat_wal`).
		Scan(&at); err != nil {
		t.Fatalf("read pg_stat_wal.stats_reset: %v", err)
	}
	return at
}

// inflateWALAverage makes the average since the WAL statistics reset need
// a surge over maxSurgeMiB: the state a young CI cluster reaches after the
// bench's own surges. The WAL is written in a transaction before the reset
// and committed after it, so its counters land at once after the reset
// however slowly the disk wrote it.
func inflateWALAverage(t *testing.T, ctx context.Context, e *Env) {
	t.Helper()
	if _, err := e.Pool.Exec(ctx, createWALTableSQL); err != nil {
		t.Fatal(err)
	}
	tx, err := e.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `INSERT INTO bench_wal
		SELECT g, repeat(md5(g::text), 32) FROM generate_series(1, 160000) g`); err != nil {
		t.Fatalf("write WAL in a transaction: %v", err)
	}
	if _, err := e.Pool.Exec(ctx, "SELECT pg_stat_reset_shared('wal')"); err != nil {
		t.Fatalf("reset WAL statistics: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	// A backend flushes its WAL counters about a second after going idle.
	var avg float64
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		var err error
		if avg, err = walAverage(ctx, e); err != nil {
			t.Fatal(err)
		}
		if _, err := surgeMiB(64, avg); err != nil {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("WAL average %.0f bytes/s after 160 MiB: still under the cap, the "+
		"precondition failed", avg)
}

// WAL a session wrote before the reset but whose counters it flushes after
// it is counted in the fresh baseline though the window's LSN range is
// quiet; the rebase must not size a surge from that baseline.
func TestRebaseWAL_LateCountersAreContaminated(t *testing.T) {
	ctx, e, _ := exclusiveEnv(t)
	if _, err := e.Pool.Exec(ctx, createWALTableSQL); err != nil {
		t.Fatal(err)
	}
	tx, err := e.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `INSERT INTO bench_wal
		SELECT g, repeat(md5(g::text), 32) FROM generate_series(1, 96000) g`); err != nil {
		t.Fatalf("write WAL in a transaction: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		time.Sleep(300 * time.Millisecond)
		done <- tx.Commit(ctx)
	}()
	err = rebaseWAL(ctx, e, 3*time.Second)
	if cerr := <-done; cerr != nil {
		t.Fatalf("commit: %v", cerr)
	}
	var c *Contaminated
	if !errors.As(err, &c) || !strings.Contains(c.Reason, "WAL statistics counted") {
		t.Fatalf("rebaseWAL with late counters = %v, want Contaminated", err)
	}
}

func TestRebaseWAL_StartsAQuietBaseline(t *testing.T) {
	ctx, e, _ := exclusiveEnv(t)
	inflateWALAverage(t, ctx, e)
	before := walStatsReset(t, ctx, e)
	if err := rebaseWAL(ctx, e, 2*time.Second); err != nil {
		t.Fatalf("rebaseWAL on a quiet cluster: %v", err)
	}
	if after := walStatsReset(t, ctx, e); !after.After(before) {
		t.Fatalf("stats_reset %s, want after %s", after, before)
	}
	avg, err := walAverage(ctx, e)
	if err != nil || avg >= quietWALRate {
		t.Fatalf("WAL average after the rebase = %.0f (%v), want under %d", avg, err,
			quietWALRate)
	}
}

func TestSizeSurge_RebasesAnInflatedBaseline(t *testing.T) {
	ctx, e, _ := exclusiveEnv(t)
	inflateWALAverage(t, ctx, e)
	before := walStatsReset(t, ctx, e)
	mb, err := sizeSurge(ctx, e, 64, 2*time.Second)
	if err != nil || mb != 64 {
		t.Fatalf("sizeSurge = %d MiB, %v; want 64 from a fresh baseline", mb, err)
	}
	if after := walStatsReset(t, ctx, e); !after.After(before) {
		t.Fatalf("stats_reset %s, want a rebase after %s", after, before)
	}
}

func TestSizeSurge_KeepsAQuietBaseline(t *testing.T) {
	ctx, e, _ := exclusiveEnv(t)
	// A plain reset, not rebaseWAL: the env's bootstrap counters may land
	// after it, which a short rebase window rightly calls contaminated, but
	// a few MiB keep the average far under the cap.
	if _, err := e.Pool.Exec(ctx, "SELECT pg_stat_reset_shared('wal')"); err != nil {
		t.Fatalf("reset WAL statistics: %v", err)
	}
	time.Sleep(1500 * time.Millisecond)
	before := walStatsReset(t, ctx, e)
	mb, err := sizeSurge(ctx, e, 64, 2*time.Second)
	if err != nil || mb < 64 || mb > maxSurgeMiB {
		t.Fatalf("sizeSurge = %d MiB, %v; want 64 to %d", mb, err, maxSurgeMiB)
	}
	if after := walStatsReset(t, ctx, e); !after.Equal(before) {
		t.Fatalf("stats_reset moved from %s to %s: a quiet baseline was reset", before,
			after)
	}
}

func TestRebaseWAL_BusyWindowIsContaminated(t *testing.T) {
	ctx, e, _ := exclusiveEnv(t)
	done := make(chan error, 1)
	go func() {
		time.Sleep(300 * time.Millisecond)
		done <- writeWAL(96)(ctx, e)
	}()
	err := rebaseWAL(ctx, e, 4*time.Second)
	if werr := <-done; werr != nil {
		t.Fatalf("background writer: %v", werr)
	}
	var c *Contaminated
	if !errors.As(err, &c) || !strings.Contains(c.Reason, "bytes/s of WAL") {
		t.Fatalf("rebaseWAL with a writer in the window = %v, want Contaminated", err)
	}
}

// Without the privilege to reset shared statistics the surge stays
// unsupported, as it was before rebasing existed, and says why.
func TestSizeSurge_UnprivilegedKeepsTheSkip(t *testing.T) {
	ctx, e, dsn := exclusiveEnv(t)
	inflateWALAverage(t, ctx, e)
	role := uniqueName("bench_rebase_")
	if _, err := e.Pool.Exec(ctx, "CREATE ROLE "+role+
		" LOGIN PASSWORD 'bench-rebase' IN ROLE pg_monitor"); err != nil {
		t.Fatalf("create role: %v", err)
	}
	t.Cleanup(func() { _, _ = e.Pool.Exec(context.Background(), "DROP ROLE "+role) })
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(role, "bench-rebase")
	// sizeSurge reads and resets statistics only; OpenEnv's bootstrap
	// needs privileges this role lacks.
	pool, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	weak := &Env{DSN: u.String(), Pool: pool}
	mb, err := sizeSurge(ctx, weak, 64, time.Second)
	var unsupported *Unsupported
	if !errors.As(err, &unsupported) || mb != 0 ||
		!strings.Contains(unsupported.Reason, "over the 512 MiB limit") ||
		!strings.Contains(unsupported.Reason, "reset the cluster's WAL statistics") {
		t.Fatalf("unprivileged sizeSurge = %d, %v; want the cap's Unsupported naming "+
			"the failed reset", mb, err)
	}
}
