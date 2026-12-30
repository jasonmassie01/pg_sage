package upgradecheck

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

type templateShape struct {
	oid      uint32
	name     string
	template bool
	open     bool
}

// Use the server's stock catalog row and read-only projections for variations.
// Never change template0 or its settings on a shared test server. Physical
// restore behavior is checked separately on single-use copies.
func TestPG19ClusterScopeStockTemplate(t *testing.T) {
	d, _ := clusterSources(t)
	tx, in := proofInput(t, d)
	stock := readStockTemplate(t, d, tx)
	for _, shape := range []templateShape{
		stock,
		{20000, stock.name, true, false},
		{stock.oid + 1, stock.name, true, false},
		{stock.oid, "TEMPLATE0", true, false},
		{stock.oid, stock.name, false, false},
		{stock.oid, stock.name, true, true},
		{1, "template1", true, true},
		{20001, "another_database", false, false},
	} {
		q := templateProjection{tx, shape, stock.oid}
		c := clusterSettings(d.ctx, q, in, Report{})
		if c == nil || !c.DefaultsComplete {
			t.Fatalf("missing projected defaults for %+v", shape)
		}
		got := c.Rows
		if shape == stock {
			if len(got) != 0 {
				t.Errorf("stock template0 defaults became restore blockers: %+v", got)
			}
			continue
		}
		if len(got) != 2 || got[0] != (SettingCount{"escape_string_warning", 1}) ||
			got[1] != (SettingCount{stringMode, 1}) {
			t.Errorf("unexpected exclusion for %+v: %+v", shape, got)
		}
	}
}

func readStockTemplate(t *testing.T, d liveDB, tx pgx.Tx) templateShape {
	t.Helper()
	// PG14 initdb records the generated template0 OID in datlastsysoid.
	// PG15 and later reserve 4 and no longer have datlastsysoid.
	expected := uint32(4)
	if d.major == 14 {
		err := tx.QueryRow(d.ctx, `SELECT datlastsysoid FROM pg_catalog.pg_database
			WHERE datname = 'template0'`).Scan(&expected)
		if err != nil || expected == 0 {
			t.Fatalf("missing PG14 template0 identity: %d, err=%v", expected, err)
		}
	}
	var stock templateShape
	err := tx.QueryRow(d.ctx, `SELECT oid, datname, datistemplate, datallowconn
		FROM pg_catalog.pg_database WHERE datname = 'template0'`).
		Scan(&stock.oid, &stock.name, &stock.template, &stock.open)
	if err != nil || stock != (templateShape{expected, "template0", true, false}) {
		t.Fatalf("expected an ordinary closed template0: %+v, err=%v", stock, err)
	}
	return stock
}

// Run the production statement selected for this source major. The actual
// inventory read remains unchanged. Inject only the two projected inputs.
type templateProjection struct {
	pgx.Tx
	shape templateShape
	stock uint32
}

func (q templateProjection) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := q.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return templateProjection{tx, q.shape, q.stock}, nil
}

func (q templateProjection) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	// Substitute two fixed projections. Bind all row data as parameters and
	// leave the actual join, scope predicate, filtering and grouping intact.
	const catalog = `(SELECT $3::oid AS oid, $4::name AS datname,
		$5::boolean AS datistemplate, $6::boolean AS datallowconn, $8::oid AS datlastsysoid)`
	const defaults = `(SELECT $3::oid AS setdatabase, 0::oid AS setrole, $7::text[] AS setconfig)`
	query := strings.NewReplacer("pg_catalog.pg_database", catalog,
		"pg_catalog.pg_db_role_setting", defaults).Replace(sql)
	values := []string{"escape_string_warning=on", "standard_conforming_strings=off"}
	s := q.shape
	return q.Tx.Query(ctx, query, append(args, s.oid, s.name, s.template, s.open, values, q.stock)...)
}
