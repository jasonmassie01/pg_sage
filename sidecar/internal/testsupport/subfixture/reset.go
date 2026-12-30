// Package subfixture prepares real logical replication counters in disposable test databases.
package subfixture

import (
	"context"
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PrimeSubscriptionReset gives a freshly created offline PG15 subscriber a real statistics
// entry. Resetting this idle fixture on PG15 left stats_reset NULL. Other majors
// keep the disconnected fixture. The caller owns the subscription and drops it after the test.
func PrimeSubscriptionReset(t testing.TB, p *pgxpool.Pool, oid uint32) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	var major int
	var name, publication, db, port string
	const query = `SELECT current_setting('server_version_num')::int/10000,
		s.subname, s.subpublications[1], d.datname, current_setting('port')
		FROM pg_catalog.pg_subscription s JOIN pg_catalog.pg_database d ON d.oid=s.subdbid
		WHERE s.oid=$1 AND d.datname=current_database() AND NOT s.subenabled
		AND s.subslotname IS NULL AND cardinality(s.subpublications)=1`
	err := p.QueryRow(ctx, query, oid).Scan(&major, &name, &publication, &db, &port)
	if err != nil {
		t.Fatalf("find disconnected reset subscriber %d: %v", oid, err)
	}
	if major != 15 {
		return
	}

	// The apply worker runs on the disposable server. Use its local socket and server port.
	q := url.Values{"port": {port}, "user": {p.Config().ConnConfig.User}}
	target := url.URL{Scheme: "postgresql", Path: "/" + db, RawQuery: q.Encode()}
	s := resetConflict{
		db:    p,
		alter: "ALTER SUBSCRIPTION " + pgx.Identifier{name}.Sanitize(),
		slot:  fmt.Sprintf("sage_reset_%d", oid),
	}
	s.publish(t, ctx, oid, pgx.Identifier{publication}.Sanitize(), target.String())
}

type resetConflict struct {
	db    *pgxpool.Pool
	alter string
	slot  string
}

// A self-publication applies its single committed insert to an already occupied primary key.
// Pre-create the slot separately so the worker never waits on its creating transaction.
func (s resetConflict) publish(t testing.TB, ctx context.Context, oid uint32, pub, target string) {
	t.Helper()
	table := pgx.Identifier{"public", s.slot}.Sanitize()
	run := func(step, query string, args ...any) {
		t.Helper()
		if _, err := s.db.Exec(ctx, query, args...); err != nil {
			t.Fatalf("prepare PG15 reset subscriber, %s: %s", step, resetFailure(err))
		}
	}
	run("create source table", "CREATE TABLE "+table+" (id int PRIMARY KEY)")
	defer s.cleanup(t, "drop source table", "DROP TABLE "+table)
	run("publish table", "CREATE PUBLICATION "+pub+" FOR TABLE "+table)
	defer s.cleanup(t, "drop publication", "DROP PUBLICATION "+pub)
	run("create slot", "SELECT pg_catalog.pg_create_logical_replication_slot($1,'pgoutput')", s.slot)
	defer s.detach(t)

	// Utility statements require simple-protocol parameter quoting. Never print the command.
	run("set local publisher", s.alter+" CONNECTION $1", pgx.QueryExecModeSimpleProtocol, target)
	run("attach slot", s.alter+" SET (slot_name=$1, disable_on_error=true)",
		pgx.QueryExecModeSimpleProtocol, s.slot)
	run("start apply", s.alter+" ENABLE")
	run("map source table", s.alter+" REFRESH PUBLICATION WITH (copy_data=false)")
	run("cause duplicate key", "INSERT INTO "+table+" VALUES (1)")
	const disabled = `SELECT NOT s.subenabled AND ss.apply_error_count=1
		FROM pg_catalog.pg_subscription s JOIN pg_catalog.pg_stat_subscription_stats ss
		ON ss.subid=s.oid WHERE s.oid=$1`
	if err := s.wait(ctx, disabled, oid); err != nil {
		t.Fatalf("wait for one PG15 apply error and automatic disablement: %v", err)
	}
}

// A utility error can quote the command or a publisher address. Keep the step and SQLSTATE.
func resetFailure(err error) string {
	if e, ok := err.(interface{ SQLState() string }); ok {
		return "SQLSTATE " + e.SQLState()
	}
	return fmt.Sprintf("%T", err)
}

func (s resetConflict) wait(ctx context.Context, query string, arg any) error {
	for {
		var ready bool
		if err := s.db.QueryRow(ctx, query, arg).Scan(&ready); err != nil || ready {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (s resetConflict) cleanup(t testing.TB, step, query string, args ...any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := s.db.Exec(ctx, query, args...); err != nil {
		t.Errorf("clean PG15 reset subscriber, %s: %s", step, resetFailure(err))
	}
}

func (s resetConflict) detach(t testing.TB) {
	t.Helper()
	s.cleanup(t, "disable apply", s.alter+" DISABLE")
	s.cleanup(t, "detach slot", s.alter+" SET (slot_name=NONE)")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	const idle = "SELECT NOT active FROM pg_catalog.pg_replication_slots WHERE slot_name=$1"
	if err := s.wait(ctx, idle, s.slot); err != nil {
		t.Errorf("wait for idle PG15 fixture slot: %v", err)
	}
	s.cleanup(t, "drop slot", "SELECT pg_catalog.pg_drop_replication_slot($1)", s.slot)
}
