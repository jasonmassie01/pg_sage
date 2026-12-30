package firstlook

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/catalogfacts"
)

// Capture the actual report statement. Every read still reaches the same
// repeatable-read transaction. Each run owns its schemas and observer.
type queryCapture struct {
	pgx.Tx
	text string
}

func (q *queryCapture) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q.text = sql
	return q.Tx.Query(ctx, sql, args...)
}

func TestSequenceReportInput(t *testing.T) {
	admin, ctx := livePool(t)
	main, other := seedSequenceZoo(t, ctx, admin)
	for _, restricted := range []bool{false, true} {
		pool := admin
		if restricted {
			pool = monitorRole(t, ctx, admin)
		}
		tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead,
			AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		func() {
			defer func() {
				if err := tx.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
					t.Errorf("rollback fixture: %v", err)
				}
			}()
			q := &queryCapture{Tx: tx}
			values, err := readSequences(ctx, q)
			if err != nil || len(values) == 0 {
				t.Fatalf("read sequences: rows=%d err=%v", len(values), err)
			}
			checkSequenceReport(t, ctx, q, restricted, main, other)
		}()
	}
}

func checkSequenceReport(t *testing.T, ctx context.Context, q *queryCapture,
	restricted bool, main, other string) {
	t.Helper()
	raw := rawSequenceRows(t, ctx, q.Tx, sequencesSQL, main, other)
	if len(raw) != 12 {
		t.Fatalf("fixture has %d raw sequences, want 12", len(raw))
	}
	var want [][]any
	for _, row := range raw {
		if row[7] == false || row[2] != nil {
			want = append(want, row)
		}
	}
	n := 9
	if restricted {
		n = 12
	}
	if len(want) != n {
		t.Fatalf("fixture yields %d reportable sequences, want %d", len(want), n)
	}
	prefix, _, ok := strings.Cut(q.text, catalogfacts.CounterColumnsFromInput)
	if !ok {
		t.Fatal("cannot inspect the report dependency input")
	}
	checkSequenceIDs(t, ctx, q, prefix, main, other, n)
	checkReportPlan(t, ctx, q)
	got := rawSequenceRows(t, ctx, q.Tx, q.text, main, other)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("report rows %v, want all ten columns of %v", got, want)
	}
}

// Count OIDs sent to the dependency walker. A raw prefix must end in the
// same place even when all preceding entries are never-used sequences.
func checkSequenceIDs(t *testing.T, ctx context.Context, q *queryCapture,
	prefix, main, other string, n int) {
	t.Helper()
	query := prefix + `
SELECT count(DISTINCT seqrelid)
FROM counter_input i JOIN pg_catalog.pg_class c ON c.oid=i.seqrelid
JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
WHERE n.nspname IN ($2, $3) AND $1::int >= 0`
	for limit, want := range map[int]int{maxSequenceRows: n, 0: 0} {
		var got int
		err := q.Tx.QueryRow(ctx, query, limit, main, other).Scan(&got)
		if err != nil || got != want {
			t.Errorf("dependency input at limit %d: got %d want %d err=%v", limit, got, want, err)
		}
	}
}

func TestSequenceReportRawLimit(t *testing.T) {
	pool, ctx := livePool(t)
	s := seedSchema(t, ctx, pool, "fl_seq_limit_", "CREATE TABLE {s}.a (k serial)",
		"CREATE SEQUENCE {s}.b", "SELECT nextval('{s}.b')")
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tx.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Errorf("rollback sequence test: %v", err)
		}
	}()
	var rank int
	err = tx.QueryRow(ctx, `SELECT pos FROM (
		SELECT n.nspname, c.relname, row_number() OVER (
			ORDER BY n.nspname::text, c.relname::text) AS pos
		FROM pg_catalog.pg_sequence q JOIN pg_catalog.pg_class c ON c.oid=q.seqrelid
		JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
		WHERE `+userSchemas+`) ranked WHERE nspname=$1 AND relname='a_k_seq'`, s).Scan(&rank)
	if err != nil || rank <= 0 {
		t.Fatalf("unused serial position=%d err=%v", rank, err)
	}
	q := &queryCapture{Tx: tx}
	if got, err := readSequences(ctx, q); err != nil || len(got) == 0 {
		t.Fatalf("read sequence report: %d rows, err=%v", len(got), err)
	}
	var seen int
	err = tx.QueryRow(ctx, "SELECT count(*) FROM ("+q.text+
		") a(ns, seq) WHERE ns=$2", rank, s).Scan(&seen)
	if err != nil || seen != 0 {
		t.Fatalf("raw limit must consume unused serial, got %d rows err=%v", seen, err)
	}
	stop, cancel := context.WithCancel(ctx)
	cancel()
	if rows, err := readSequences(stop, tx); !errors.Is(err, context.Canceled) || rows != nil {
		t.Fatalf("canceled read returned %v, err=%v", rows, err)
	}
}

// Guard the filtered statement independently of the all-row comparison.
func checkReportPlan(t *testing.T, ctx context.Context, q *queryCapture) {
	t.Helper()
	var raw []byte
	err := q.Tx.QueryRow(ctx, "EXPLAIN (FORMAT JSON) "+q.text, maxSequenceRows).Scan(&raw)
	if err != nil {
		t.Fatalf("explain report: %v", err)
	}
	var plans []struct{ Plan planNode }
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("decode %d plans: %v", len(plans), err)
	}
	scans := dependScans(plans[0].Plan, nil)
	if len(scans) != 2 {
		t.Fatalf("want two dependency probes, got %d", len(scans))
	}
	for _, s := range scans {
		if !strings.Contains(s.IndexCond, "objid = ") {
			t.Errorf("unkeyed dependency probe: %s (%q)", s.NodeType, s.IndexCond)
		}
	}
	counts := make(map[string]int)
	var visit func(planNode)
	visit = func(n planNode) {
		counts[n.Relation]++
		for _, child := range n.Plans {
			visit(child)
		}
	}
	visit(plans[0].Plan)
	for _, rel := range []string{"pg_class", "pg_namespace"} {
		if counts[rel] != 2 {
			t.Errorf("want one sequence and one owner lookup in %s, got %d", rel, counts[rel])
		}
	}
}
