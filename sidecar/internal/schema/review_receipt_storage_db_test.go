package schema

import "testing"

// Receipts are replaced as a set in one statement. The table's pages need
// room for another version of every row without maintaining the primary key.
// Existing bootstrap lock tests cover competing callers and cancelled boots.
func TestReviewReceiptStorage(t *testing.T) {
	pool := freshSchemaPool(t, "receipt_storage")
	ctx := t.Context()
	for run := 0; run < 2; run++ {
		if run == 1 {
			mustExec(t, pool, "ALTER TABLE sage.review_producer_receipt RESET (fillfactor)")
			bootstrapWithRetry(t, ctx, pool)
		}
		var ready bool
		err := pool.QueryRow(ctx, `SELECT COALESCE(reloptions @>
			ARRAY['fillfactor=50','autovacuum_vacuum_threshold=10',
			      'autovacuum_vacuum_scale_factor=0.05'],false)
			FROM pg_class WHERE oid='sage.review_producer_receipt'::regclass`).Scan(&ready)
		if err != nil || !ready {
			t.Errorf("bootstrap %d: receipt storage configured=%v, err=%v", run, ready, err)
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `INSERT INTO sage.review_producer_receipt
		(database_name,category,version,state,started_at,finished_at,expires_at,uncovered)
		SELECT 'orders', 'category_' || i, 'cycle/1','success',now(),now(),now(),0
		FROM generate_series(1,113) i`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `UPDATE sage.review_producer_receipt
		SET finished_at=clock_timestamp() WHERE database_name='orders'`); err != nil {
		t.Fatal(err)
	}
	var total, hot int
	err = tx.QueryRow(ctx, `SELECT n_tup_upd,n_tup_hot_upd FROM pg_stat_xact_user_tables
		WHERE relid='sage.review_producer_receipt'::regclass`).Scan(&total, &hot)
	if err != nil || total != 113 || 2*hot < total {
		t.Fatalf("receipt refresh: %d HOT of %d updates, want at least half of 113: %v", hot, total, err)
	}
}
