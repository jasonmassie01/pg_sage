//go:build integration || e2e

package advisor

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/testdb"
)

// waitForFixtureDeadTuples waits until pg_stat_user_tables shows the
// seeded dead tuples, once the seeding session has reported them
// (testdb.FlushIdleSessions): PostgreSQL 14 sends a session's counts only
// as a statement ends 500 ms or more after its last report, never while
// it idles, and its collector applies them asynchronously. Scenarios that
// read dead-tuple counts must not race it.
func waitForFixtureDeadTuples(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		var dead int64
		err := pool.QueryRow(context.Background(), `SELECT COALESCE((SELECT n_dead_tup
			FROM pg_stat_user_tables WHERE relid = 'public.advisor_fixture'::regclass), 0)`,
		).Scan(&dead)
		if err != nil {
			t.Fatalf("read advisor fixture stats: %v", err)
		}
		if dead > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("statistics never reported the seeded dead tuples")
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// seedAuditWorkload makes advisor scenarios independent of preexisting user data.
func seedAuditWorkload(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	_, err := pool.Exec(ctx, `
  CREATE TABLE IF NOT EXISTS public.advisor_fixture (
   id integer PRIMARY KEY, payload text
  ) WITH (autovacuum_enabled=false);
  TRUNCATE public.advisor_fixture;
  INSERT INTO public.advisor_fixture SELECT i, repeat('fixture',30)
   FROM generate_series(1,500) i;
  DELETE FROM public.advisor_fixture WHERE id <= 200;
  ANALYZE public.advisor_fixture`)
	if err != nil {
		t.Fatalf("seed advisor workload: %v", err)
	}
	if err := testdb.FlushIdleSessions(ctx, pool); err != nil {
		t.Fatalf("report the seeded statistics: %v", err)
	}
	waitForFixtureDeadTuples(t, pool)
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, "DROP TABLE IF EXISTS public.advisor_fixture"); err != nil {
			t.Errorf("clean advisor workload: %v", err)
		}
	})
}
