package migration

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/testdb"
)

func readerEightPool(t *testing.T) (context.Context, *pgxpool.Pool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	pool, err := pgxpool.New(ctx, testdb.CreateDatabase(t, "reader_eight"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	mustExecAll(t, ctx, pool,
		"CREATE SCHEMA app",
		"CREATE SEQUENCE app.ids AS integer",
		"CREATE TABLE app.orders (id bigint DEFAULT nextval('app.ids'), region int)",
		"INSERT INTO app.orders(region) VALUES (1)",
		"CREATE VIEW app.live_orders AS SELECT id, region FROM app.orders",
		"CREATE VIEW app.constants AS SELECT 1",
		"CREATE TABLE app.ranges (id bigint) PARTITION BY RANGE (id)")
	return ctx, pool
}

type readerEightLock struct {
	ddl, target, mode, writer, lock string
}

// Verify both the actual granted lock and its effect on a separate client.
// The control write must succeed again after rollback.
func TestReaderEightLocks(t *testing.T) {
	ctx, pool := readerEightPool(t)
	const insert = "INSERT INTO app.orders(region) VALUES(3)"
	for _, tc := range []readerEightLock{
		{"CREATE OR REPLACE VIEW app.live_orders AS SELECT id, region FROM app.orders " +
			"WHERE region IS NOT NULL", "app.live_orders", "AccessExclusiveLock",
			"UPDATE app.live_orders SET region=2 WHERE id=1", lockAccessExclusive},
		{"CREATE OR REPLACE VIEW app.constants AS SELECT 1", "app.constants",
			"AccessExclusiveLock", "SELECT * FROM app.constants", lockAccessExclusive},
		{"ALTER SEQUENCE app.ids AS bigint", "app.ids", "ShareRowExclusiveLock",
			insert, lockShareRowExclusive},
		{"ALTER SEQUENCE app.ids OWNED BY app.orders.id", "app.ids", "ShareRowExclusiveLock",
			insert, lockShareRowExclusive},
		{"CREATE INDEX concurrently$orders ON app.orders(id)", "app.orders", "ShareLock",
			insert, "SHARE"},
	} {
		t.Run(tc.ddl, func(t *testing.T) {
			readerEightHold(t, ctx, pool, tc)
			if tag, err := pool.Exec(ctx, tc.writer); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("control after rollback: %v %v", tag, err)
			}
			r, err := Review(ctx, pool, tc.ddl, ReviewOptions{})
			if err != nil || len(r.Statements) != 1 || r.ExitCode() == 0 {
				t.Fatalf("server blocked %q but review returned %+v %v", tc.writer, r, err)
			}
			st := r.Statements[0]
			if len(st.Hazards) != 1 || st.Hazards[0].Table != tc.target ||
				st.Hazards[0].LockLevel != tc.lock || st.LockTimeoutMissing !=
				(tc.lock == lockAccessExclusive) {
				t.Errorf("expected %s on %s: %+v", tc.lock, tc.target, st)
			}
		})
	}
}

func readerEightHold(t *testing.T, ctx context.Context, pool *pgxpool.Pool, tc readerEightLock) {
	t.Helper()
	owner, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer readerEightRollback(t, ctx, owner)
	if _, err = owner.Exec(ctx, tc.ddl); err != nil {
		t.Fatal(err)
	}
	var locked bool
	err = owner.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_locks
        WHERE pid=pg_backend_pid() AND relation=$1::regclass AND granted AND mode=$2)`,
		tc.target, tc.mode).Scan(&locked)
	if err != nil || !locked {
		t.Fatalf("expected server lock %s on %s: %v", tc.mode, tc.target, err)
	}
	writer, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer readerEightRollback(t, ctx, writer)
	if _, err = writer.Exec(ctx, "SET LOCAL lock_timeout='100ms'"); err != nil {
		t.Fatal(err)
	}
	_, err = writer.Exec(ctx, tc.writer)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("expected lock timeout, got %v", err)
	}
	t.Logf("%s on %s blocked %q with %s", tc.mode, tc.target, tc.writer, pgErr.Code)
}

func readerEightRollback(t *testing.T, ctx context.Context, tx pgx.Tx) {
	t.Helper()
	if err := tx.Rollback(ctx); err != nil {
		t.Error(err)
	}
}

func TestReaderEightIndexCatalog(t *testing.T) {
	ctx, pool := readerEightPool(t)
	for _, suffix := range []string{
		"app.absent(id)", "app.orders(missing)", "app.orders(id, missing)",
		"app.orders(id) INCLUDE (missing)", "app.ranges(id)", "app.live_orders(id)",
		`app.orders("ID")`,
	} {
		for _, prefix := range []string{"CREATE INDEX ", "CREATE INDEX CONCURRENTLY "} {
			sql := prefix + "idx ON " + suffix
			r, err := Review(ctx, pool, sql, ReviewOptions{})
			if err != nil || len(r.Statements) != 1 {
				t.Fatalf("%q: %+v %v", sql, r, err)
			}
			readerEightNoCopy(t, r.Statements[0])
			if r.ExitCode() == 0 || r.Statements[0].Note == "" {
				t.Errorf("expected target guidance for %s: %+v", sql, r)
			}
		}
	}
	const valid = "CREATE INDEX CONCURRENTLY idx ON app.orders(id,region)"
	r, err := Review(ctx, pool, valid, ReviewOptions{})
	if err != nil || r.ExitCode() != 0 || len(r.Statements) != 1 {
		t.Fatalf("lost valid build: %+v %v", r, err)
	}
	var untouched bool
	err = pool.QueryRow(ctx, "SELECT to_regclass('app.idx') IS NULL").Scan(&untouched)
	if err != nil || !untouched {
		t.Fatalf("lint ran caller SQL: %v", err)
	}
	stop, cancel := context.WithCancel(ctx)
	cancel()
	r, err = Review(stop, pool, valid, ReviewOptions{PGVersion: 19})
	if !errors.Is(err, ErrCatalogUnavailable) || r.ExitCode() == 0 ||
		!strings.Contains(err.Error(), "cancel") {
		t.Errorf("expected failed target read: %+v %v", r, err)
	}
}
