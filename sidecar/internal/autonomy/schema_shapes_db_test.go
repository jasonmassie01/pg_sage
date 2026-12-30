package autonomy

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/schemaguard"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// The view expands into a second table and namespace lookup. Count plan nodes
// regardless of which scan type or join order this server chooses.
func TestSchemaShapesSingleCatalogPass(t *testing.T) {
	pool := requireAutonomyDB(t)
	plan, err := testdb.Explain(t.Context(), pool, "", schemaShapesSQL)
	if err != nil {
		t.Fatalf("explain schema shapes: %v", err)
	}
	scans := map[string]int{}
	plan.Walk(func(n testdb.PlanNode) { scans[n.Relation]++ })
	if scans["pg_class"] != 1 || scans["pg_namespace"] != 1 {
		t.Fatalf("pg_class scans = %d, pg_namespace scans = %d, want one each:\n%s",
			scans["pg_class"], scans["pg_namespace"], plan)
	}
}

// Freeze the original query so the server's own view defines the counters
// for this major. Compare all rows, including schema and table ordering.
const viewSchemaShapesSQL = `
SELECT n.nspname::text, array_agg(c.relname::text ORDER BY c.relname),
       COALESCE(sum(COALESCE(s.seq_scan, 0) + COALESCE(s.idx_scan, 0) +
                    COALESCE(s.n_tup_ins, 0) + COALESCE(s.n_tup_upd, 0) +
                    COALESCE(s.n_tup_del, 0)), 0)::bigint
FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
LEFT JOIN pg_stat_user_tables s ON s.relid = c.oid
WHERE c.relkind IN ('r', 'p')
  AND n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast', 'sage')
  AND n.nspname !~ '^pg_(toast_)?temp_'
GROUP BY n.nspname
ORDER BY n.nspname`

// This read has no arguments or shared Go state. Existing FamilyDetector
// tests cover concurrent locks and the transition from active to idle.
func TestSchemaShapesMatchTableStatistics(t *testing.T) {
	pool := requireAutonomyDB(t)
	idle := createTextFamily(t, pool, "sgfrest", 1, 1)
	seedShapeActivity(t, pool)
	tx, err := pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatalf("begin shape comparison: %v", err)
	}
	defer func() {
		if err := tx.Rollback(context.Background()); err != nil {
			t.Errorf("roll back shape comparison: %v", err)
		}
	}()
	if _, err := tx.Exec(t.Context(), "CREATE TEMP TABLE sgf_temp (x int)"); err != nil {
		t.Fatalf("create temporary table: %v", err)
	}
	want := schemaShapeRows(t, tx, viewSchemaShapesSQL)
	got := schemaShapeRows(t, tx, schemaShapesSQL)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("schema shapes differ from pg_stat_user_tables:\ngot %+v\nwant %+v", got, want)
	}
	activeSeen, idleSeen := false, false
	for _, shape := range got {
		switch shape.Schema {
		case "sgfload":
			tables := []string{"a_heap", "p_leaf", "p_parent", "z_active"}
			activeSeen = shape.Activity > 0 && slices.Equal(shape.Tables, tables)
		case idle.schemas[0]:
			idleSeen = shape.Activity == 0 && slices.Equal(shape.Tables, []string{idle.child(1)})
		}
	}
	if !activeSeen || !idleSeen {
		t.Fatalf("expected active tables and an idle copy, got %+v", got)
	}
}

func schemaShapeRows(t *testing.T, tx pgx.Tx, sql string) []schemaguard.SchemaShape {
	t.Helper()
	rows, err := tx.Query(t.Context(), sql)
	if err != nil {
		t.Fatalf("query schema shapes: %v", err)
	}
	shapes, err := pgx.CollectRows(rows, pgx.RowToStructByPos[schemaguard.SchemaShape])
	if err != nil {
		t.Fatalf("scan schema shapes: %v", err)
	}
	return shapes
}

func seedShapeActivity(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	execAll(t, pool, "CREATE SCHEMA sgfload")
	t.Cleanup(func() { execAll(t, pool, "DROP SCHEMA sgfload CASCADE") })
	execAll(t, pool, `CREATE TABLE sgfload.z_active (id int, k int, n int);
		CREATE INDEX by_id ON sgfload.z_active (id);
		CREATE INDEX by_k ON sgfload.z_active (k);
		CREATE TABLE sgfload.a_heap (id int);
		CREATE TABLE sgfload.p_parent (id int) PARTITION BY LIST (id);
		CREATE TABLE sgfload.p_leaf PARTITION OF sgfload.p_parent FOR VALUES IN (1);
		CREATE VIEW sgfload.v AS SELECT 1 AS id`)
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("acquire shape writer: %v", err)
	}
	defer conn.Release()
	// The writer can repeat this batch if PostgreSQL 14 loses a statistics
	// report. Only the fixture repeats, never the query under test.
	const activity = `INSERT INTO sgfload.a_heap VALUES (1);
		SELECT * FROM sgfload.a_heap;
		INSERT INTO sgfload.p_parent VALUES (1);
		INSERT INTO sgfload.z_active SELECT i, i + 10, 0 FROM generate_series(1, 8) i;
		SET LOCAL enable_seqscan = off;
		SET LOCAL enable_bitmapscan = off;
		SELECT * FROM sgfload.z_active WHERE id = 1;
		SELECT * FROM sgfload.z_active WHERE k = 12;
		UPDATE sgfload.z_active SET n = 1 WHERE id = 3;
		DELETE FROM sgfload.z_active WHERE id = 4`
	if _, err := conn.Exec(t.Context(), activity); err != nil {
		t.Fatalf("generate schema activity: %v", err)
	}
	const shown = `SELECT n_tup_ins > 0 AND n_tup_upd > 0 AND n_tup_del > 0
		AND (SELECT count(*) = 2 FROM pg_stat_user_indexes
		     WHERE relid = 'sgfload.z_active'::regclass AND idx_scan > 0)
		AND EXISTS (SELECT FROM pg_stat_user_tables
		            WHERE relid = 'sgfload.a_heap'::regclass AND seq_scan > 0)
		AND EXISTS (SELECT FROM pg_stat_user_tables
		            WHERE relid = 'sgfload.p_leaf'::regclass AND n_tup_ins > 0)
		FROM pg_stat_user_tables WHERE relid = 'sgfload.z_active'::regclass`
	if err := testdb.ReportStats(t.Context(), conn, shown, activity); err != nil {
		t.Fatalf("show scans of both indexes and heap, writes and partition activity: %v", err)
	}
}
