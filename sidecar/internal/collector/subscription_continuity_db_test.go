package collector

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// One isolated session provides synthetic catalog rows to the production
// collector. No subscriptions, workers or publisher connections are created.
func TestSignalContinuityCatalogPages(t *testing.T) {
	cfg := testPool(t).Config().Copy()
	cfg.MaxConns, cfg.MinConns = 1, 0
	ctx := context.Background()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	_, err = pool.Exec(ctx, `CREATE TEMP VIEW pg_subscription AS
        SELECT n::oid AS oid, 'demo_'||lpad(n::text,4,'0') AS subname,
               false AS subenabled, d.oid AS subdbid
        FROM generate_series(1,401) n CROSS JOIN pg_catalog.pg_database d
        WHERE d.datname=current_database();
        CREATE TEMP VIEW pg_stat_subscription AS
        SELECT NULL::oid AS subid, NULL::int AS pid, 'apply'::text AS worker_type,
               NULL::pg_lsn AS received_lsn,NULL::pg_lsn AS latest_end_lsn,
               NULL::timestamptz AS latest_end_time,NULL::timestamptz AS last_msg_receipt_time
        WHERE false;
        CREATE TEMP VIEW pg_stat_subscription_stats AS
        SELECT n::oid AS subid, (n=1)::int::bigint AS apply_error_count,
               0::bigint AS sync_table_error_count,(n=401)::int::bigint AS sync_seq_error_count,
               NULL::timestamptz AS stats_reset FROM generate_series(1,401) n`)
	if err != nil {
		t.Fatal(err)
	}
	c := New(pool, testConfig(), 190000, noopLog)
	subs, err := c.collectSubscriptions(ctx)
	if err != nil || len(subs) != 401 {
		t.Fatalf("catalog returned %d rows: %v", len(subs), err)
	}
	for i, s := range subs {
		if s.OID != uint32(i+1) || s.ApplyErrorCount == nil || s.SyncSeqErrorCount == nil ||
			(*s.ApplyErrorCount == 1) != (i == 0) || (*s.SyncSeqErrorCount == 1) != (i == 400) {
			t.Fatalf("page boundary lost identity, count or order at %d: %+v", i, s)
		}
	}
	canceled, stop := context.WithCancel(ctx)
	stop()
	if partial, err := c.collectSubscriptions(canceled); err == nil || partial != nil {
		t.Fatalf("canceled scan: %d records, %v", len(partial), err)
	}
}
