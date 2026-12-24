package rolework

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/extschema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// These tests redirect the counters to session-local fixtures.
// The full producer and executor round trip is in read_db_test.go.
type counterSession struct {
	*pgx.Conn
	namespace string
}

func (c counterSession) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "FROM pg_catalog.pg_extension e") {
		return c.Conn.QueryRow(ctx, "SELECT $1::text,''::text,''::text", c.namespace)
	}
	return c.Conn.QueryRow(ctx, sql, args...)
}

func TestDailyCounterFailureModes(t *testing.T) {
	ctx := t.Context()
	if got, ok, err := Read(ctx, nil, 0, 0); err != nil || ok || got.MB != 0 {
		t.Fatalf("missing RAM: %#v, %t, %v", got, ok, err)
	}
	conn, err := pgx.Connect(ctx, testdb.SkipUnlessLive(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	q := counterSession{Conn: conn}
	if _, ok, err := Read(ctx, q, 1<<40, 0); ok || !errors.Is(err, extschema.ErrExtensionAbsent) {
		t.Fatalf("missing extension: %t, %v", ok, err)
	}
	q.namespace = "missing_stats"
	if _, ok, err := Read(ctx, q, 1<<40, 0); ok || err == nil || !strings.Contains(err.Error(), "role spill baseline") {
		t.Fatalf("bad baseline: %t, %v", ok, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if values, err := Observe(canceled, q, 42, nil); values != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %v, %v", values, err)
	}
}

const observationFixture = `CREATE TEMP VIEW pg_stat_statements_info AS
 SELECT to_timestamp(12) AS stats_reset, 4::bigint AS dealloc;
 CREATE FUNCTION pg_temp.pg_stat_statements(boolean) RETURNS TABLE (
 userid oid,queryid bigint,calls bigint,temp_blks_written bigint,dbid oid)
 LANGUAGE sql AS $$
 SELECT r.*,d.oid FROM pg_database d,
 (VALUES (42::oid,1::bigint,3::bigint,0::bigint),(42,2,5,0),(43,2,100,100),
 (42,3,101,700)) r WHERE d.datname=current_database()
 $$`

func TestObservedSpillTracksOnlyTheWholeCohort(t *testing.T) {
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, testdb.SkipUnlessLive(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err = conn.Exec(ctx, observationFixture); err != nil {
		t.Fatal(err)
	}
	q := counterSession{Conn: conn, namespace: "pg_temp"}
	ids := []int64{1, 2}
	got, err := Observe(ctx, q, 42, ids)
	want := map[string]float64{"calls": 8, "bytes": 0, "role": 42, "epoch": 12e6, "dealloc": 4}
	if err != nil || !maps.Equal(got, want) || !slices.Equal(ids, []int64{1, 2}) {
		t.Fatalf("zero spills with calls: %v, %v", got, err)
	}
	for _, missing := range [][]int64{nil, {2, 4}, {2, 2}} {
		got, err = Observe(ctx, q, 42, missing)
		if got != nil || !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("partial %v: %v, %v", missing, got, err)
		}
	}
}
