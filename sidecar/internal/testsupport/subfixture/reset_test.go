package subfixture

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/testdb"
)

// A private database keeps this offline subscriber independent of concurrent
// analyzer and delivery tests even on a server with a shared replication catalog.
func TestResetFixture(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	p, err := pgxpool.New(ctx, testdb.CreateDatabase(t, "subfixture"))
	if err != nil {
		t.Fatal("configure isolated reset fixture")
	}
	defer p.Close()
	const create = `CREATE SUBSCRIPTION subject CONNECTION '' PUBLICATION reset_source
		WITH (connect=false, create_slot=false, enabled=false, copy_data=false, slot_name=NONE)`
	if _, err := p.Exec(ctx, create); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := p.Exec(t.Context(), "DROP SUBSCRIPTION subject"); err != nil {
			t.Errorf("drop subscriber: %s", resetFailure(err))
		}
	}()
	var oid uint32
	var major int
	const lookup = `SELECT oid, current_setting('server_version_num')::int/10000
		FROM pg_catalog.pg_subscription WHERE subname='subject' AND subdbid=(
			SELECT oid FROM pg_catalog.pg_database WHERE datname=current_database())`
	if err := p.QueryRow(ctx, lookup).Scan(&oid, &major); err != nil || oid == 0 {
		t.Fatalf("reset subscriber %d: %v", oid, err)
	}
	PrimeSubscriptionReset(t, p, oid)
	slot := fmt.Sprintf("sage_reset_%d", oid)
	checkRetired(t, ctx, p, oid, slot)
	if major == 15 {
		var count int
		const read = `SELECT apply_error_count FROM pg_catalog.pg_stat_subscription_stats
			WHERE subid=$1`
		if err := p.QueryRow(ctx, read, oid).Scan(&count); err != nil || count != 1 {
			t.Fatalf("one real apply error required, found %d: %v", count, err)
		}
	}
	checkIdleCleanup(t, ctx, p, oid, slot)
}

func checkRetired(t *testing.T, ctx context.Context, p *pgxpool.Pool, oid uint32, slot string) {
	t.Helper()
	const query = `SELECT NOT subenabled AND subslotname IS NULL
		AND NOT EXISTS(SELECT FROM pg_catalog.pg_replication_slots WHERE slot_name=$2)
		AND NOT EXISTS(SELECT FROM pg_catalog.pg_publication WHERE pubname='reset_source')
		AND pg_catalog.to_regclass('public.' || $2::text) IS NULL
		FROM pg_catalog.pg_subscription WHERE oid=$1`
	var retired bool
	if err := p.QueryRow(ctx, query, oid, slot).Scan(&retired); err != nil || !retired {
		t.Fatalf("subscriber left resources after cleanup, retired=%t: %v", retired, err)
	}
}

// An interruption between slot creation and startup must not strand the slot.
func checkIdleCleanup(t *testing.T, ctx context.Context, p *pgxpool.Pool, oid uint32, slot string) {
	t.Helper()
	s := resetConflict{db: p, slot: slot, alter: "ALTER SUBSCRIPTION subject"}
	const create = "SELECT pg_catalog.pg_create_logical_replication_slot($1,'pgoutput')"
	if _, err := p.Exec(ctx, create, slot); err != nil {
		t.Fatalf("prepare inactive slot: %s", resetFailure(err))
	}
	s.detach(t)
	checkRetired(t, ctx, p, oid, slot)
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	err := s.wait(stopped, "SELECT $1::bool", true)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("stopped wait: got %v, want cancellation", err)
	}
}

func TestResetFailure(t *testing.T) {
	err := &pgconn.PgError{Code: "23505", Message: "fixture row content"}
	if got := resetFailure(err); got != "SQLSTATE 23505" {
		t.Fatalf("unexpected database diagnostic: %s", got)
	}
	other := errors.New("fixture row content")
	if got := resetFailure(other); got != fmt.Sprintf("%T", other) {
		t.Fatalf("unexpected local diagnostic: %s", got)
	}
}
