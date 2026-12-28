package upgradecheck

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/testdb"
)

// Exercise the catalog read on every supported server including PG18, where
// no later target is known. No same-major upgrade is submitted.
func TestUpgradeSlotScopeAndRelease(t *testing.T) {
	base := upgradeSlotServer(t)
	slot := "scope_" + randomSuffix(t)
	t.Run("own_database", func(t *testing.T) {
		d := newDBOn(t, base, "")
		other := newDBOn(t, base, "")
		createUpgradeSlot(t, d, slot)
		tx, in := currentCatalog(t, d)
		in.target.Method = PGUpgrade
		got, err := checkReplication(d.ctx, tx, in)
		if err != nil {
			t.Fatalf("read replication for the source: %v", err)
		}
		assertU3(t, d, in.target.Major, got)
		if got.Rows[0]["slot"] != slot {
			t.Fatal("the upgrade check did not return the fixture slot")
		}
		tx, in = currentCatalog(t, other)
		// Keep the method fixed. A new logical deployment also needs
		// destination checks, independent of sibling slot ownership.
		in.target.Method = PGUpgrade
		hidden, err := checkReplication(other.ctx, tx, in)
		if err != nil || hidden.Status != Pass || hidden.Total != 0 || len(hidden.Rows) != 0 {
			t.Fatalf("unexpected sibling replication report: %+v, err=%v", hidden, err)
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatal("cannot connect to inspect the exclusive server after fixture cleanup")
	}
	defer conn.Close(ctx)
	var released bool
	err = conn.QueryRow(ctx, `SELECT NOT EXISTS (
		SELECT FROM pg_replication_slots WHERE slot_name=$1)`, slot).Scan(&released)
	if err != nil || !released {
		t.Fatalf("logical slot still retains WAL after cleanup: released=%v err=%v", released, err)
	}
}

// A logical slot needs a consistent snapshot across the cluster. A separate
// database on a busy server cannot isolate it from other transactions.
func upgradeSlotServer(t *testing.T) string {
	t.Helper()
	testdb.SkipUnlessLive(t)
	return testdb.Exclusive(t, "create logical slots without waiting for unrelated transactions")
}

func createUpgradeSlot(t *testing.T, d liveDB, slot string) {
	t.Helper()
	var actual string
	err := d.pool.QueryRow(d.ctx, `SELECT slot_name
		FROM pg_create_logical_replication_slot($1, 'test_decoding')`, slot).Scan(&actual)
	if err != nil || actual != slot {
		t.Fatalf("create the upgrade fixture's logical slot: name=%q err=%v", actual, err)
	}
}

// This runs after the source pool closes and before releasing the controller.
// It still runs when setup or a catalog check fails or its context expires.
func dropUpgradeDB(t *testing.T, admin *pgx.Conn, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if _, err := admin.Exec(ctx, `SELECT pg_drop_replication_slot(slot_name)
		FROM pg_replication_slots WHERE database = $1 AND slot_type = 'logical'`, name); err != nil {
		t.Errorf("drop logical slots for database %s: %v", name, err)
	}
	if _, err := admin.Exec(ctx, "DROP DATABASE IF EXISTS "+
		pgx.Identifier{name}.Sanitize()+" WITH (FORCE)"); err != nil {
		t.Errorf("drop database %s: %v", name, err)
	}
}
