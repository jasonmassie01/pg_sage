package optimizer

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// The fixture owns a disposable database. Each bucket represents 1,000
// requests at 20 ms. No epoch break and no gap can inflate the measured rate.
func dayOfQueries(t *testing.T, pool *pgxpool.Pool, snap *collector.Snapshot, id int64) {
	t.Helper()
	if err := schema.Bootstrap(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	snap.CollectedAt = now
	snap.System.RelationStatsEpoch = now.Add(-24 * time.Hour)
	start := now.Truncate(time.Hour).Add(-24 * time.Hour)
	tag, err := pool.Exec(t.Context(), `WITH hours AS (
      INSERT INTO sage.query_rollup_coverage
        (hour,sampled_exec_ms,sampled_queryids,epoch_breaks,dealloc_delta,snapshots,epoch_source)
      SELECT $1::timestamptz+h*interval '1 hour',20000,1,0,0,4,'recorded'
      FROM generate_series(0,23) h RETURNING hour
    )
    INSERT INTO sage.query_rollup_hourly
      (queryid,hour,calls,exec_ms,rows,shared_blks_hit,shared_blks_read,
       temp_blks_read,temp_blks_written,epoch_break,pairs)
    SELECT $2,hour,1000,20000,10000,20000,1000,0,0,false,3 FROM hours`, start, id)
	if err != nil || tag.RowsAffected() != 24 {
		t.Fatalf("history: %v, %v", tag, err)
	}
}

func TestMeasuredPlanWithoutHistoryCannotBeVerified(t *testing.T) {
	pool := floorDatabase(t, true)
	if err := schema.Bootstrap(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	o := floorOptimizer(pool)
	tc, ok, err := o.TableContext(t.Context(), floorSnapshot(), "public.orders")
	if err != nil || !ok {
		t.Fatalf("context %t: %v", ok, err)
	}
	a := o.Admit(t.Context(), Recommendation{IndexType: "btree",
		DDL: "CREATE INDEX CONCURRENTLY orders_c ON public.orders (customer_id)"}, tc)
	if a.Outcome != AdmitRejected || a.Rec.Validated || a.Rec.Worth == nil ||
		a.Rec.Worth.HoursSeen != 0 || a.Rec.WhatIfMeasured == 0 {
		t.Fatalf("missing hours must withhold a measured index: %+v", a)
	}
}

func measuredSession(t *testing.T) *pgxpool.Pool {
	t.Helper()
	admin, err := pgxpool.New(t.Context(), testdb.CreateDatabase(t, "measured_session"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	return hypopgSessionPoolOn(t, admin)
}
