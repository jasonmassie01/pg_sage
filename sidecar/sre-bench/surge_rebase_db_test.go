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

const rebaseReason = "resets the cluster's WAL statistics (pg_stat_reset_shared('wal'))"

func exclusiveEnv(t *testing.T) (context.Context, *Env, string) {
	t.Helper()
	testdb.SkipUnlessLive(t)
	dsn := testdb.Exclusive(t, rebaseReason)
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

// inflateWALAverage resets the WAL statistics and writes WAL at once, so
// the average since the reset needs a surge over maxSurgeMiB: the state a
// young CI cluster reaches after the bench's own surges.
func inflateWALAverage(t *testing.T, ctx context.Context, e *Env) {
	t.Helper()
	if _, err := e.Pool.Exec(ctx, "SELECT pg_stat_reset_shared('wal')"); err != nil {
		t.Fatalf("reset WAL statistics: %v", err)
	}
	if err := writeWAL(160)(ctx, e); err != nil {
		t.Fatalf("write WAL: %v", err)
	}
	avg, err := walAverage(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := surgeMiB(64, avg); err == nil {
		t.Fatalf("WAL average %.0f bytes/s after 160 MiB: still under the cap, the "+
			"precondition failed", avg)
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
	if err := rebaseWAL(ctx, e, time.Second); err != nil {
		t.Fatalf("rebaseWAL: %v", err)
	}
	before := walStatsReset(t, ctx, e)
	mb, err := sizeSurge(ctx, e, 64, 2*time.Second)
	if err != nil || mb != 64 {
		t.Fatalf("sizeSurge = %d MiB, %v; want 64", mb, err)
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
