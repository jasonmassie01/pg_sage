package firstlook

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pg-sage/sidecar/internal/testdb"
)

// Reverse creation order, one full unused page, then used rows on both sides
// of a page boundary. Another schema reuses the very first sequence name.
const sequenceBoundsFixture = `
-- CreateDatabase may install pg_hint_plan with a sequence in hint_plan.hints.
-- Keep page boundaries exact in this test's own disposable database.
DROP EXTENSION IF EXISTS pg_hint_plan;
CREATE SCHEMA a_bounds;
CREATE SCHEMA b_bounds;
CREATE SCHEMA sage;
CREATE SEQUENCE sage.excluded;
CREATE SEQUENCE b_bounds.q0001;
DO $body$
BEGIN
  FOR i IN REVERSE 2000..1 LOOP
    EXECUTE format('CREATE SEQUENCE a_bounds.q%s', lpad(i::text, 4, '0'));
  END LOOP;
END $body$;
CREATE TABLE a_bounds.src (id integer PRIMARY KEY, other bigint);
ALTER SEQUENCE a_bounds.q0001 OWNED BY a_bounds.src.other;
ALTER SEQUENCE a_bounds.q1001 CYCLE OWNED BY a_bounds.src.id;
CREATE TABLE a_bounds.child (id smallint DEFAULT nextval('a_bounds.q2000'));
SELECT setval('a_bounds.q1001', 2140000000), setval('a_bounds.q2000', 32000),
       setval('b_bounds.q0001', 5)`

// An isolated database fixes the exact raw positions and confines ANALYZE.
// No concurrent reader state is shared. Each observation uses a fresh snapshot.
func TestFirstLookSequenceBounds(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	conn, err := pgx.Connect(ctx, testdb.CreateDatabase(t, "firstlook_sequences"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(ctx, sequenceBoundsFixture); err != nil {
		t.Fatal(err)
	}
	for _, stage := range []string{"fresh", "analyzed"} {
		if stage == "analyzed" {
			_, err := conn.Exec(ctx, `ANALYZE pg_catalog.pg_sequence, pg_catalog.pg_class,
				pg_catalog.pg_depend, pg_catalog.pg_attrdef, pg_catalog.pg_attribute,
				pg_catalog.pg_constraint, pg_catalog.pg_index`)
			if err != nil {
				t.Fatal(err)
			}
		}
		t.Run(stage, func(t *testing.T) {
			tx := sequenceSnapshot(t, ctx, conn)
			checkSequenceInputs(t, ctx, tx)
			checkSequencePages(t, ctx, tx)
			checkUnreadableSequencePages(t, ctx, tx)
		})
	}
	t.Run("later_error", func(t *testing.T) {
		tx := &observedSequenceTx{Tx: sequenceSnapshot(t, ctx, conn), failAt: 3}
		got, err := readSequences(ctx, tx)
		var dbErr *pgconn.PgError
		if got != nil || !errors.As(err, &dbErr) || dbErr.Code != "22012" {
			t.Fatalf("late divide by zero returned %d rows and %v, want nil and 22012",
				len(got), err)
		}
	})
}

func sequenceSnapshot(t *testing.T, ctx context.Context, conn *pgx.Conn) pgx.Tx {
	t.Helper()
	opts := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	tx, err := conn.BeginTx(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tx.Rollback(context.Background()); err != nil {
			t.Errorf("close sequence snapshot: %v", err)
		}
	})
	if _, err := tx.Exec(ctx, "SET LOCAL jit = off"); err != nil {
		t.Fatal(err)
	}
	return tx
}

// Inspect the actual input to both dependency probes. A LIMIT on the final
// projection alone returns the right rows while still walking every sequence.
func checkSequenceInputs(t *testing.T, ctx context.Context, tx pgx.Tx) {
	t.Helper()
	prefix, _, ok := strings.Cut(sequencesSQL, ", batches AS MATERIALIZED")
	if !ok {
		t.Fatal("missing sequence dependency batches")
	}
	const expected = `, wanted AS (
		SELECT c.oid FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind = 'S' AND n.nspname IN ('a_bounds', 'b_bounds')
		ORDER BY n.nspname::text, c.relname::text, c.oid LIMIT $1
	)
	SELECT (SELECT count(*) FROM counter_input), count(*) FROM (
		SELECT seqrelid FROM counter_input EXCEPT ALL SELECT oid FROM wanted
	) extra`
	for _, limit := range []int{0, 1, 999, 1000, 1001, 2000, 2001, maxSequenceRows} {
		var n, extra int
		err := tx.QueryRow(ctx, prefix+expected, limit).Scan(&n, &extra)
		if err != nil {
			t.Fatalf("dependency input at limit %d: %v", limit, err)
		}
		if n != min(limit, 2001) || extra != 0 {
			t.Errorf("limit %d sent %d sequence IDs to the walker, %d outside selection",
				limit, n, extra)
		}
	}
}

// Observe PostgreSQL's own row counts. The failure case substitutes a real
// server error after earlier pages have already supplied a finding.
type observedSequenceTx struct {
	pgx.Tx
	pages  []pgx.Rows
	failAt int
}

func (tx *observedSequenceTx) Query(ctx context.Context, q string, args ...any) (pgx.Rows, error) {
	if !strings.Contains(q, "pg_sequence_last_value") {
		return tx.Tx.Query(ctx, q, args...)
	}
	if len(tx.pages)+1 == tx.failAt {
		return tx.Tx.Query(ctx, "SELECT 1 / 0")
	}
	rows, err := tx.Tx.Query(ctx, q, args...)
	if err == nil {
		tx.pages = append(tx.pages, rows)
	}
	return rows, err
}

func checkSequencePages(t *testing.T, ctx context.Context, tx pgx.Tx) {
	t.Helper()
	trace := &observedSequenceTx{Tx: tx}
	got, err := readSequences(ctx, trace)
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	for i, rows := range trace.pages {
		n := rows.CommandTag().RowsAffected()
		if n > 1000 {
			t.Errorf("sequence statement %d read %d rows, maximum 1000", i+1, n)
		}
		total += n
	}
	if total != 2001 {
		t.Errorf("read %d raw rows, want all 2001 user sequences including unused ones", total)
	}
	want := []Sequence{
		{Schema: "a_bounds", Name: "q1001", LastValue: i64(2140000000),
			Min: 1, Max: math.MaxInt64, Increment: 1,
			OwnerColumn: "a_bounds.src.id", OwnerType: "integer"},
		{Schema: "a_bounds", Name: "q2000", LastValue: i64(32000),
			Min: 1, Max: math.MaxInt64, Increment: 1,
			OwnerColumn: "a_bounds.child.id", OwnerType: "smallint"},
		{Schema: "b_bounds", Name: "q0001", LastValue: i64(5),
			Min: 1, Max: math.MaxInt64, Increment: 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ordered used sequences = %+v, want %+v", got, want)
	}
}

// Reuse the same snapshot under a monitoring role. Every row must survive
// the Go filter and keep its owner even when the last value is unavailable.
func checkUnreadableSequencePages(t *testing.T, ctx context.Context, tx pgx.Tx) {
	t.Helper()
	if _, err := tx.Exec(ctx, "SET LOCAL ROLE pg_monitor"); err != nil {
		t.Fatal(err)
	}
	got, err := readSequences(ctx, tx)
	if err != nil || len(got) != 2001 {
		t.Fatalf("monitor saw %d rows, want 2001 unreadable sequences, error %v", len(got), err)
	}
	for i, row := range got {
		schema, n := "a_bounds", i+1
		if i == 2000 {
			schema, n = "b_bounds", 1
		}
		if row.Schema != schema || row.Name != fmt.Sprintf("q%04d", n) || row.LastValue != nil {
			t.Fatalf("monitor row %d = %+v, want unreadable %s.q%04d", i, row, schema, n)
		}
	}
	if got[0].OwnerColumn != "a_bounds.src.other" || got[0].OwnerType != "bigint" ||
		got[1000].Cycle || got[1000].OwnerType != "integer" || got[1999].OwnerType != "smallint" {
		t.Errorf("monitor bindings at boundaries: %+v, %+v, %+v", got[0], got[1000], got[1999])
	}
}

// readSequences keeps a caller-owned snapshot open. A first-look pass owns
// its transactions and supplies a fresh one for each subsequent page.
func readSequences(ctx context.Context, tx pgx.Tx) ([]Sequence, error) {
	return readSequencePages(ctx, tx, nil)
}
