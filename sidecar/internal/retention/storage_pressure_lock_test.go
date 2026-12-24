package retention

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/partition"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// Size probes take ACCESS SHARE even on disabled histories. A lock on one table
// must defer the size pass without changing a pooled session's lock policy.
func TestStoragePressureDefersWhenAHistoryRelationIsLocked(t *testing.T) {
	pool, ctx := requireDB(t)
	plainQueryStore(t, ctx)
	lockPolicy := func() string {
		t.Helper()
		var setting string
		if err := pool.QueryRow(ctx, "SHOW lock_timeout").Scan(&setting); err != nil {
			t.Fatal(err)
		}
		return setting
	}
	before := lockPolicy()
	conn, err := pgx.Connect(ctx, testdb.SkipUnlessLive(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(ctx, "LOCK TABLE sage.query_store IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	c := New(pool, config.DefaultConfig(), noopLog)
	guard, cancel := context.WithTimeout(ctx, 2*partition.LockTimeout)
	defer cancel()
	start := time.Now()
	excess, err := c.historyPressure(guard)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "55P03" || excess != 0 ||
		time.Since(start) >= partition.LockTimeout {
		t.Fatalf("unbounded or partial storage estimate: excess=%d err=%v", excess, err)
	}
	if after := lockPolicy(); after != before {
		t.Fatalf("lock_timeout changed from %s to %s", before, after)
	}
}
