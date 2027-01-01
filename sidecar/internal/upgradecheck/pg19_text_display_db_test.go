package upgradecheck

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Use a real provider lookup but mask one recorded version in the projection.
// The regular database row, if requested, is an ordinary version discrepancy.
type lateRecordedGap struct {
	pgx.Tx
	mismatch bool
}

func (q lateRecordedGap) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := q.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return lateRecordedGap{tx, q.mismatch}, nil
}

func (q lateRecordedGap) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if sql == icuCollationSQL {
		return (noRecordedVersion{q.Tx}).Query(ctx, sql, args...)
	}
	if q.mismatch && sql == dbCollationSQL {
		const catalog = `FROM (
          SELECT datname, oid, '0.0'::text AS datcollversion FROM pg_catalog.pg_database
        ) d`
		sql = strings.Replace(sql, "FROM pg_catalog.pg_database d", catalog, 1)
	}
	return q.Tx.Query(ctx, sql, args...)
}

// Exercise both the per-query cap and the merged display limit with real
// collations sorted before "terms". All state is private to a fresh database.
func TestPG19NamedLibcBeyondSample(t *testing.T) {
	for _, many := range []bool{false, true} {
		t.Run(strconv.FormatBool(many), func(t *testing.T) {
			t.Parallel()
			d := boundsTextSource(t)
			count := MaxRows
			if many || d.major == 14 {
				count++
			}
			d.exec(t, "CREATE COLLATION public.terms (provider=libc, locale='en_US.utf8')")
			for i := 1; i < count; i++ {
				name := pgx.Identifier{"public", "early" + strconv.Itoa(i)}.Sanitize()
				d.exec(t, "CREATE COLLATION "+name+" (provider=icu, locale='en', version='0.0')")
			}
			tx, in := proofInput(t, d)
			got, err := checkCollations(d.ctx, lateRecordedGap{tx, !many}, in)
			if err != nil || got.Status != Warn || !got.Incomplete || !got.inventoryGap ||
				got.SQLState != "" || got.Total != MaxRows+1 || len(got.Rows) != MaxRows ||
				got.Totals["collation"] != count || strings.Contains(got.Reason, "REFRESH VERSION") {
				t.Fatalf("PG%d missing uncertainty at %d rows: %+v, %v", d.major, count, got, err)
			}
			for _, r := range got.Rows {
				if r["qualified"] == "public.terms" && r["actual"] != "" && r["recorded"] == "" {
					return
				}
			}
			t.Fatalf("missing the affected collation among %d examples", len(got.Rows))
		})
	}
}

func TestRehearsalVersionGapDetail(t *testing.T) {
	t.Parallel()
	for _, r := range []Row{
		{"kind": "collation", "qualified": "public.term", "actual": "2.39"},
		{"kind": "database", "name": "east", "recorded": "2.38"},
	} {
		var re ReindexSection
		re.addDrift(Check{Rows: []Row{r}})
		detail := re.driftDetail()
		if len(re.Drift) != 1 || !strings.Contains(detail, "unavailable") ||
			!strings.Contains(detail, "2.3") || strings.Contains(detail, "changed collation") {
			t.Errorf("claimed a confirmed change with a missing side: %s", detail)
		}
	}
	// Older saved briefs may have no recorded string at all.
	item := CollationDrift{Kind: "database", Name: "west", Actual: "2.39"}
	if !strings.Contains(item.description(), "recorded unavailable, actual 2.39") {
		t.Errorf("saved record lost the gap: %s", item.description())
	}
}

func TestPG19NamedLibcEmptyAtLimit(t *testing.T) {
	t.Parallel()
	d := boundsTextSource(t)
	for i := range MaxRows {
		name := pgx.Identifier{"public", "early" + strconv.Itoa(i)}.Sanitize()
		d.exec(t, "CREATE COLLATION "+name+" (provider=icu, locale='en', version='0.0')")
	}
	d.exec(t, "CREATE COLLATION public.terms (provider=icu, locale='en', version='')")
	tx, in := proofInput(t, d)
	const version = `SELECT collversion, pg_collation_actual_version(oid)
        FROM pg_catalog.pg_collation WHERE oid='public.terms'::regcollation`
	var recorded, actual string
	if err := tx.QueryRow(d.ctx, version).Scan(&recorded, &actual); err != nil ||
		recorded != "" || actual == "" {
		t.Fatalf("unknown version not present on PG%d: %q %q %v", d.major, recorded, actual, err)
	}
	got, err := checkCollations(d.ctx, tx, in)
	if err != nil || got.Status != Warn || !got.Incomplete || !got.inventoryGap ||
		got.Total != MaxRows+1 || len(got.Rows) != MaxRows || got.SQLState != "" ||
		!strings.Contains(got.Reason, "unavailable") || strings.Contains(got.Reason, "REFRESH") {
		t.Fatalf("unrecognized version gap on PG%d: %s %v", d.major, got.Reason, err)
	}
	if r := got.Rows[0]; r["qualified"] != "public.terms" || r["recorded"] != "" ||
		r["actual"] != actual {
		t.Fatalf("reported the wrong first row: %+v", r)
	}
}
