package schema

import (
	"context"
	"testing"
)

// Each monitored database owns the checkpoint. Rebootstrap must leave
// measurements intact and invalid counters must not become evidence.
func TestSignalContinuityObservationSchema(t *testing.T) {
	pool, ctx := requireDB(t)
	bootstrapWithRetry(t, ctx, pool)
	_, err := pool.Exec(ctx, `INSERT INTO sage.subscription_observation
        (subscription_oid,apply_count,table_count,sequence_count,stats_reset,observed_at)
        VALUES (4032109876::oid,0,3,7,NULL,now())`)
	if err != nil {
		t.Fatalf("save initial counters: %v", err)
	}
	t.Cleanup(func() {
		_, err := pool.Exec(context.Background(),
			"DELETE FROM sage.subscription_observation WHERE subscription_oid=4032109876::oid")
		if err != nil {
			t.Error(err)
		}
	})
	bootstrapWithRetry(t, ctx, pool)
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM sage.subscription_observation
        WHERE subscription_oid=4032109876::oid AND apply_count=0 AND table_count=3
        AND sequence_count=7 AND stats_reset IS NULL`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rebootstrap changed the durable baseline: %d %v", n, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE sage.subscription_observation
        SET table_count=-1 WHERE subscription_oid=4032109876::oid`); err == nil {
		t.Fatal("invalid negative counter was accepted")
	}
}
