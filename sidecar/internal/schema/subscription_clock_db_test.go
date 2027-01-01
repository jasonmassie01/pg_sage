package schema

import "testing"

// Simulate the prior subscription inventory with a pinned ledger entry.
// The catalog is real. The generic bootstrap tests cover concurrent boots.
func TestBootstrap_SubscriberReadClock(t *testing.T) {
	pool := freshSchemaPool(t, "schema_subscription_read_at")
	ctx := t.Context()
	const old = `INSERT INTO sage.subscription_inventory(observed_at,revision)
        VALUES ('2026-03-01 00:00:00+00',29);
        ALTER TABLE sage.subscription_inventory DROP COLUMN read_at;
        DELETE FROM sage.schema_migrations WHERE id='ddlSubscriptionReadAt'`
	if _, err := pool.Exec(ctx, old); err != nil {
		t.Fatal(err)
	}
	steps, _ := goldenChecksums(t)
	previous := steps["ddlSubscriptionInventory"]
	const pin = "UPDATE sage.schema_migrations SET checksum=$1 WHERE id='ddlSubscriptionInventory'"
	if n, err := pool.Exec(ctx, pin, previous); err != nil || n.RowsAffected() != 1 {
		t.Fatalf("could not stage previous ledger: %v %v", n, err)
	}
	if err := Bootstrap(ctx, pool); err != nil {
		t.Fatalf("upgrade with a recorded inventory: %v", err)
	}
	const state = `SELECT revision=29 AND observed_at='2026-03-01 00:00:00+00' AND read_at IS NULL
        FROM sage.subscription_inventory WHERE singleton`
	var preserved bool
	if err := pool.QueryRow(ctx, state).Scan(&preserved); err != nil || !preserved {
		t.Fatalf("upgrade fabricated a read or changed the previous revision: %v %v", preserved, err)
	}
	assertBootRunsNoDDL(t, pool)
	rows := ledgerRows(t, pool)
	if rows["ddlSubscriptionInventory"] != previous || rows["ddlSubscriptionReadAt"] == "" {
		t.Errorf("expected immutable inventory and an independent clock step")
	}
}
