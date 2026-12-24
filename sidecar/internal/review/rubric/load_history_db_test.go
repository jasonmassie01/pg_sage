package rubric

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/histstore"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// T6 round 1 (review-01a): snapshots in either store cannot certify a producer run.
// Receipt reads are scoped to this database. No concurrency test: the loader holds
// no state between calls.
func TestLoaderDB_ProducersReadTheMetaHistoryOfThisDatabaseOnly(t *testing.T) {
	monitored, ctx := livePool(t)
	meta, err := pgxpool.New(ctx, testdb.CreateDatabase(t, "rubricmeta"))
	if err != nil {
		t.Fatalf("connect the meta database: %v", err)
	}
	t.Cleanup(meta.Close)
	if err := schema.Bootstrap(ctx, meta); err != nil {
		t.Fatalf("bootstrap the meta database: %v", err)
	}
	if err := schema.BootstrapHistoryStore(ctx, meta); err != nil {
		t.Fatalf("make the meta database a history store: %v", err)
	}
	// The monitored database's own table has a snapshot (an old copy, or
	// rows written before the move to meta): it must not count.
	execAll(t, ctx, monitored, "DELETE FROM sage.snapshots",
		`INSERT INTO sage.snapshots (collected_at, category, data)
		 VALUES (now(), 'system', '{}'::jsonb)`)
	// Another database's history in the shared meta store must not count.
	execAll(t, ctx, meta, `INSERT INTO sage.snapshots (collected_at, category, data,
		database_id) VALUES (now(), 'system', '{}'::jsonb, 8)`)
	store, err := histstore.NewMeta(meta, 7)
	if err != nil {
		t.Fatalf("meta store: %v", err)
	}
	t.Cleanup(histstore.Register(monitored, "orders", store))
	l := &DBLoader{Pool: monitored, Database: "orders"}
	before := l.findings(ctx)
	if before.Err != nil || findingResult(before, "query_regression").Status != StatusUnknown {
		t.Fatalf("cross-scope snapshot became proof: %+v", before)
	}
	execAll(t, ctx, meta, `INSERT INTO sage.snapshots (collected_at, category, data,
  database_id) VALUES (now()-interval '2 days', 'system', '{}'::jsonb, 7)`)
	after := l.findings(ctx)
	for _, cat := range []string{"query_regression", "migration_safety", "forecast_disk_growth"} {
		if got := findingResult(after, cat); after.Err != nil || got.Status != StatusUnknown {
			t.Fatalf("snapshot incorrectly certified %s: %+v", cat, got)
		}
	}
}

// A broken producer store is distinguishable from missing evidence.
func TestLoaderDB_UnreadableProducerReceipts(t *testing.T) {
	p, ctx := livePool(t)
	closed, err := pgxpool.New(ctx, p.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	_, err = (&DBLoader{Pool: closed, Database: "orders"}).receipts(ctx)
	if err == nil || !strings.Contains(err.Error(), "producer receipts of orders") {
		t.Fatalf("receipt error missing scope: %v", err)
	}
}
