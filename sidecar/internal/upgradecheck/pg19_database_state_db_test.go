package upgradecheck

import (
	"context"
	"maps"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/testdb"
)

// The snapshot and savepoints are real. Substitute selected source catalog rows,
// including states that would be unsafe to create on a shared test server.
type databaseStateProjection struct {
	pgx.Tx
	ids      []uint32
	name     string
	open     bool
	limit    int32
	template bool
}

func (q databaseStateProjection) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := q.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	q.Tx = tx
	return q, nil
}

func (q databaseStateProjection) Query(ctx context.Context, sql string, args ...any) (
	pgx.Rows, error) {
	const rows = `(SELECT oid, $3::name AS datname, $4::bool AS datallowconn,
		$5::int AS datconnlimit, $6::bool AS datistemplate, 6 AS encoding
		FROM pg_catalog.unnest($2::oid[]) AS ids(oid)) AS pg_database`
	if strings.Contains(sql, "pg_catalog.pg_database") {
		sql = strings.Replace(sql, "pg_catalog.pg_database", rows, 1)
		args = append(args, q.ids, q.name, q.open, q.limit, q.template)
	}
	return q.Tx.Query(ctx, pre19CatalogSQL(sql), args...)
}

func databaseStateSnapshot(t *testing.T) pgx.Tx {
	t.Helper()
	tx, err := testdb.Pool(t).BeginTx(t.Context(), pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tx.Rollback(context.Background()); err != nil {
			t.Errorf("end database state snapshot: %v", err)
		}
	})
	return tx
}

func stateInput19() input {
	return input{src: source{major: 18}, target: Target{Major: 19, Method: PGUpgrade}}
}

func TestPG19DatabaseStateEligibility(t *testing.T) {
	t.Parallel()
	tx := databaseStateSnapshot(t)
	for _, tc := range []struct {
		name     string
		open     bool
		limit    int32
		template bool
		want     Status
	}{
		{"private_closed", false, -1, false, Block},
		{"private_invalid", true, -2, false, Block},
		{"private_both", false, -2, false, Block},
		{"private_other", true, -3, false, Pass},
		{"private_default", true, -1, false, Pass},
		{"private_zero", true, 0, false, Pass},
		{"private_one", true, 1, false, Pass},
		{"template0", false, -1, true, Pass},
		{"template0", false, -2, false, Pass},
		{"template0", true, -1, true, Block},
		{"template0", true, 0, false, Block},
		{"TEMPLATE0", false, -1, true, Block},
		{"template1", false, -1, true, Block},
		{"template1", true, -1, true, Pass},
	} {
		q := databaseStateProjection{tx, []uint32{4294967295}, tc.name, tc.open,
			tc.limit, tc.template}
		c := objects19(t.Context(), q, stateInput19())
		if c == nil || c.Status != tc.want || c.Incomplete || c.SQLState != "" {
			t.Fatalf("case %+v: unexpected verdict %+v", tc, c)
		}
		if tc.want == Pass {
			if c.Total != 0 || len(c.Rows) != 0 || len(c.Totals) != 0 {
				t.Errorf("case %+v: unexpected evidence %+v", tc, c)
			}
			continue
		}
		checkStateEvidence(t, c)
	}
}

func checkStateEvidence(t *testing.T, c *Check) {
	t.Helper()
	want := Row{"kind": "database_state", "object": "4294967295"}
	if c.Total != 1 || !maps.Equal(c.Totals, map[string]int{"database_state": 1}) ||
		len(c.Rows) != 1 || !maps.Equal(c.Rows[0], want) {
		t.Fatalf("expected exactly one database OID: %+v", c)
	}
	for _, word := range []string{"template0", "connection", "invalid", "copy", "pg_upgrade"} {
		if !strings.Contains(c.Reason, word) || strings.Contains(c.Reason, "private_") {
			t.Errorf("expected %q in guidance without a source name: %s", word, c.Reason)
		}
	}
}

func TestPG19DatabaseStateSample(t *testing.T) {
	t.Parallel()
	q := databaseStateProjection{Tx: databaseStateSnapshot(t), name: "private_closed"}
	in := stateInput19()
	in.src.major = 14
	c := objects19(t.Context(), q, in)
	if c == nil || c.Status != Pass || c.Incomplete || c.Total != 0 || len(c.Rows) != 0 {
		t.Fatalf("empty catalog: %+v", c)
	}
	for i := MaxRows + 7; i >= 7; i-- {
		q.ids = append(q.ids, uint32(i))
	}
	c = objects19(t.Context(), q, in)
	if c == nil || c.Status != Block || c.Incomplete || c.Total != MaxRows+1 ||
		c.Totals["database_state"] != MaxRows+1 || len(c.Rows) != MaxRows {
		t.Fatalf("lost count or sample limit: %+v", c)
	}
	for i, row := range c.Rows {
		want := Row{"kind": "database_state", "object": strconv.Itoa(i + 7)}
		if !maps.Equal(row, want) {
			t.Fatalf("expected numeric OID order at %d: got %v want %v", i, row, want)
		}
	}
}

func TestPG19DatabaseStatePartial(t *testing.T) {
	t.Parallel()
	q := databaseStateProjection{Tx: databaseStateSnapshot(t), ids: []uint32{4294967295},
		name: "private_closed"}
	for _, tc := range []struct {
		missing string
		want    Status
	}{
		{"datconnlimit", Unknown},
		{"pg_catalog.pg_cast", Block},
	} {
		c := objects19(t.Context(), missingCatalog{q, tc.missing}, stateInput19())
		if c == nil || c.Status != tc.want || !c.Incomplete || c.SQLState != "42P01" ||
			strings.Contains(c.Reason, "fixture_missing") {
			t.Fatalf("missing %s: %+v", tc.missing, c)
		}
		if tc.want == Block {
			checkStateEvidence(t, c)
		} else if c.Total != 0 || len(c.Rows) != 0 || !strings.Contains(c.Reason, "database") {
			t.Errorf("lost read failure or invented evidence: %+v", c)
		}
	}
}

func TestPG19DatabaseStateScope(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		from, to int
		method   string
	}{
		{13, 19, PGUpgrade}, {19, 19, PGUpgrade}, {17, 18, PGUpgrade},
		{18, 19, Logical}, {18, 19, BlueGreen},
	} {
		in := input{src: source{major: tc.from}, target: Target{Major: tc.to, Method: tc.method}}
		if c := objects19(t.Context(), nil, in); c != nil {
			t.Errorf("unexpected physical PG19 evidence for %+v: %+v", tc, c)
		}
	}
}

// A simulated PG14–18 source on a PG19 runner cannot contain the two
// built-in casts introduced in 19. Keep all user objects and every earlier
// server's real catalog. Only the database-state projection uses this.
func pre19CatalogSQL(sql string) string {
	if sql != casts19SQL {
		return sql
	}
	const casts = `(SELECT * FROM pg_catalog.pg_cast
		WHERE current_setting('server_version_num')::int < 190000 OR oid >= 16384) AS pg_cast`
	return strings.Replace(sql, "pg_catalog.pg_cast", casts, 1)
}

func TestPG19DatabaseStateNativeCasts(t *testing.T) {
	tx := databaseStateSnapshot(t)
	src, err := readSource(t.Context(), tx)
	if err != nil {
		t.Fatal(err)
	}
	rows, n, err := readPart(t.Context(), tx, []string{"object"}, casts19SQL)
	expected := 0
	if src.major >= 19 {
		expected = 2
	}
	if err != nil || n != expected || len(rows) != expected {
		t.Fatalf("PG%d built-in cast count %d, rows %v, err %v", src.major, n, rows, err)
	}
	view := databaseStateProjection{Tx: tx}
	rows, n, err = readPart(t.Context(), view, []string{"object"}, casts19SQL)
	if err != nil || n != 0 || len(rows) != 0 {
		t.Fatalf("earlier source projection returned %v (%d), %v", rows, n, err)
	}
}
