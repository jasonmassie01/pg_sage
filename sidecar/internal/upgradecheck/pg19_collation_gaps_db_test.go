package upgradecheck

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Keep the real version function, locale and database OID. Mask only the
// recorded version in this snapshot. No catalog writes or global settings.
type noRecordedVersion struct{ pgx.Tx }

func (q noRecordedVersion) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := q.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return noRecordedVersion{tx}, nil
}

func (q noRecordedVersion) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	switch sql {
	case dbCollationSQL:
		sql = strings.Replace(sql, "FROM pg_catalog.pg_database d",
			"FROM (SELECT datname, oid, NULL::text AS datcollversion FROM pg_catalog.pg_database) d",
			1)
	case icuCollationSQL:
		const catalog = `FROM (
          SELECT oid, collname, collnamespace, collprovider, collencoding,
                 CASE WHEN collname='terms' THEN NULL::text ELSE collversion END AS collversion
          FROM pg_catalog.pg_collation
        ) c`
		sql = strings.Replace(sql, "FROM pg_catalog.pg_collation c", catalog, 1)
	}
	return q.Tx.Query(ctx, sql, args...)
}

func TestPG19NamedLibcRecordedGap(t *testing.T) {
	t.Parallel()
	d := boundsTextSource(t)
	d.exec(t, "CREATE COLLATION public.terms (provider=libc, locale='en_US.utf8')",
		"CREATE COLLATION public.binary_order (provider=libc, locale='C')")
	tx, in := proofInput(t, d)
	control, err := checkCollations(d.ctx, tx, in)
	if err != nil || control.Total != 0 || control.Incomplete || control.Status != Pass {
		t.Fatalf("current or unversioned control: %+v %v", control, err)
	}
	var version string
	const actual = `SELECT pg_collation_actual_version('public.terms'::regcollation)`
	if err := tx.QueryRow(d.ctx, actual).Scan(&version); err != nil || version == "" {
		t.Fatalf("expected a versioned locale: %q %v", version, err)
	}
	c, err := checkCollations(d.ctx, noRecordedVersion{tx}, in)
	wantDB := 0
	if d.major >= 15 {
		wantDB = 1
	}
	if err != nil || c.Status != Warn || !c.Incomplete || !c.inventoryGap || c.SQLState != "" ||
		c.Totals["collation"] != 1 || c.Totals["database"] != wantDB ||
		len(c.Rows) != 1+wantDB || c.Total != len(c.Rows) ||
		!strings.Contains(c.Reason, "unavailable") {
		t.Fatalf("PG%d missing recorded versions: %+v %v", d.major, c, err)
	}
	for _, r := range c.Rows {
		if r["recorded"] != "" || r["actual"] == "" ||
			r["kind"] == "collation" && (r["qualified"] != "public.terms" || r["actual"] != version) ||
			r["kind"] == "database" && r["name"] != d.name {
			t.Errorf("mixed version evidence: %+v", r)
		}
	}
	in.target.Method = Logical
	prior, err := checkCollations(d.ctx, noRecordedVersion{tx}, in)
	if err != nil || prior.Status != Pass || prior.Incomplete || prior.Total != 0 {
		t.Errorf("changed previous logical scope: %+v %v", prior, err)
	}
}
