package upgradecheck

import (
	"context"
	"testing"
	"time"
)

// A list may explicitly publish a stored generated column even when the
// publication-wide setting is none. FULL still disallows a list.
// Mutate one publication at a time. The partition fixture handles concurrent changes.
type listGenPhase struct {
	name, ddl, attrs, policy, columns, cause string
}

func listGenCases(major int) []listGenPhase {
	const start = "CREATE PUBLICATION lg FOR TABLE public.totals WITH (publish='update, delete')"
	if major < 18 {
		return []listGenPhase{{"ordinary", start, "", "", "", "--"}}
	}
	const stored = "ALTER PUBLICATION lg SET (publish_generated_columns=stored)"
	const reset = "ALTER PUBLICATION lg SET (publish_generated_columns=none)"
	const included = "ALTER PUBLICATION lg SET TABLE public.totals (qty, total)"
	const base = "ALTER PUBLICATION lg SET TABLE public.totals (qty)"
	return []listGenPhase{
		{"implicit-none", start, "", "n", "qty", "GG"},
		{"explicit-none", included, "[1, 2]", "n", "qty,total", "CC"},
		{"base-none", base, "[1]", "n", "qty", "CC"},
		{"base-stored", stored, "[1]", "s", "qty", "CC"},
		{"explicit-stored", included, "[1, 2]", "s", "qty,total", "CC"},
		{"explicit-reset", reset, "[1, 2]", "n", "qty,total", "CC"},
		{"implicit-reset", "ALTER PUBLICATION lg SET TABLE public.totals", "", "n", "qty", "GG"},
		{"recovered", stored, "", "s", "qty,total", "--"},
	}
}

type listGenReceipt struct {
	PG, Version                             int
	Phase, Attrs, Policy, Columns, Expected string
	Catalog, Matched                        bool
	Writes                                  []overlapWrite
}

func (g *listGenReceipt) catalog(t *testing.T, d liveDB, p listGenPhase) {
	t.Helper()
	const q = `SELECT current_setting('server_version_num')::int,
  c.relreplident='f' AND a.attgenerated='s' AND f.pubupdate AND f.pubdelete
    AND NOT (f.pubinsert OR f.pubtruncate OR f.puballtables)
    AND (SELECT count(*) FROM pg_catalog.pg_publication)=1
    AND NOT EXISTS (SELECT FROM public.totals),
  coalesce(to_jsonb(m)->>'prattrs', ''), coalesce(to_jsonb(f)->>'pubgencols',''),
  CASE WHEN current_setting('server_version_num')::int >= 180000 THEN
    (SELECT string_agg(col,',' ORDER BY ord)
       FROM jsonb_array_elements_text(to_jsonb(v)->'attnames') WITH ORDINALITY AS n(col,ord))
    ELSE '' END
FROM pg_catalog.pg_class c
JOIN pg_catalog.pg_attribute a ON a.attrelid=c.oid AND a.attname='total'
JOIN pg_catalog.pg_publication_rel m ON m.prrelid=c.oid
JOIN pg_catalog.pg_publication f ON f.oid=m.prpubid
JOIN pg_catalog.pg_publication_tables v ON v.pubname=f.pubname
WHERE c.oid='public.totals'::regclass AND v.schemaname='public' AND v.tablename='totals'
  AND f.pubname='lg' AND current_database()=$1`
	err := d.pool.QueryRow(d.ctx, q, d.name).Scan(
		&g.Version, &g.Catalog, &g.Attrs, &g.Policy, &g.Columns)
	if err != nil {
		t.Fatalf("PG%d %s catalog read %T %s", d.major, p.name, err, sqlState(err))
	}
	g.Catalog = g.Catalog && g.Version/10000 == d.major && g.Attrs == p.attrs &&
		g.Policy == p.policy && g.Columns == p.columns
}

func (p listGenPhase) observe(t *testing.T, d liveDB) bool {
	t.Helper()
	d.exec(t, p.ddl, "TRUNCATE public.totals")
	g := listGenReceipt{PG: d.major, Phase: p.name, Expected: p.cause}
	defer overlapLog(t, "LISTGENDB", &g)
	g.catalog(t, d, p)
	tab := overlapTables[2]
	if tab.name != overlapOther || tab.kind != "s" || tab.mode != "full" {
		t.Fatal("expected public stored table with FULL")
	}
	var db overlapDB
	insert := db.write(d, "INSERT", tab.insert, tab.read, "-", "(5,10)")
	row := "(7,14)"
	var left []string
	if p.cause != "--" {
		row = "(5,10)"
		left = []string{row}
	}
	update := db.write(d, "UPDATE", tab.update, tab.read, p.cause[:1], row)
	del := db.write(d, "DELETE", tab.del, tab.read, p.cause[1:], left...)
	g.Writes = db.Writes
	g.Matched = g.Catalog && insert && update && del
	if !g.Matched {
		t.Errorf("PG%d %s membership or writes diverged from prediction", d.major, p.name)
	}
	return g.Matched
}

func listGenCleanup(t *testing.T, d liveDB, phases *int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, drop := d.pool.Exec(ctx, "DROP PUBLICATION IF EXISTS lg")
	var left int
	read := d.pool.QueryRow(ctx, "SELECT count(*) FROM pg_catalog.pg_publication").Scan(&left)
	clean := drop == nil && read == nil && left == 0
	if !clean {
		t.Errorf("PG%d cleanup drop %T read %T remaining %d", d.major, drop, read, left)
	}
	overlapLog(t, "LISTGENEND", map[string]any{"PG": d.major, "Phases": *phases, "Clean": clean})
}

func TestPG19PublicationListGenerated(t *testing.T) {
	d := newDB(t, "")
	const ready = `SELECT current_database()=$1 AND NOT pg_is_in_recovery()
    AND NOT EXISTS (SELECT FROM pg_catalog.pg_publication)`
	var empty bool
	err := d.pool.QueryRow(d.ctx, ready, d.name).Scan(&empty)
	if err != nil || !empty || d.major < 14 || d.major > 19 {
		t.Fatalf("expected disposable PG14-19 primary, PG%d got %T", d.major, err)
	}
	count := 0
	defer listGenCleanup(t, d, &count)
	d.exec(t, `CREATE TABLE public.totals (
    qty integer NOT NULL, total integer GENERATED ALWAYS AS (qty * 2) STORED)`,
		"ALTER TABLE public.totals REPLICA IDENTITY FULL")
	for _, p := range listGenCases(d.major) {
		ok := p.observe(t, d)
		want := map[string]string{}
		if p.cause != "--" {
			want[overlapOther] = p.cause
		}
		for _, method := range []string{PGUpgrade, Logical, BlueGreen} {
			a := overlapAdvice{PG: d.major, Phase: p.name, Method: method, Expected: want,
				Compared: ok, Errors: []string{}}
			a.inspect(t, d)
		}
		count++
	}
}
