package upgradecheck

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	overlapLines = `dispatch."Line Items"`
	overlapLocal = "dispatch.totals"
	overlapOther = "public.totals"
	overlapDrop  = "DROP PUBLICATION IF EXISTS ov_a, ov_b, ov_local, ov_mix, ov_wide"
)

type overlapTable struct{ name, mode, kind, insert, update, del, read string }

var overlapTables = [...]overlapTable{
	{overlapLines, "full", "",
		`INSERT INTO dispatch."Line Items" VALUES (5,10)`,
		`UPDATE dispatch."Line Items" SET qty=7,total=14 WHERE qty=5`,
		`DELETE FROM dispatch."Line Items"`,
		`SELECT ARRAY(SELECT ROW(qty,total)::text FROM dispatch."Line Items")`},
	{overlapLocal, "full", "s",
		"INSERT INTO dispatch.totals(qty) VALUES (5)",
		"UPDATE dispatch.totals SET qty=7 WHERE qty=5",
		"DELETE FROM dispatch.totals",
		"SELECT ARRAY(SELECT ROW(qty,total)::text FROM dispatch.totals)"},
	{overlapOther, "full", "s",
		"INSERT INTO public.totals(qty) VALUES (5)",
		"UPDATE public.totals SET qty=7 WHERE qty=5",
		"DELETE FROM public.totals",
		"SELECT ARRAY(SELECT ROW(qty,total)::text FROM public.totals)"},
	{"public.notes", "default", "",
		"INSERT INTO public.notes VALUES (5,10)",
		"UPDATE public.notes SET qty=7,total=14 WHERE qty=5",
		"DELETE FROM public.notes",
		"SELECT ARRAY(SELECT ROW(qty,total)::text FROM public.notes)"},
	{"public.archive", "nothing", "",
		"INSERT INTO public.archive VALUES (5,10)",
		"UPDATE public.archive SET qty=7,total=14 WHERE qty=5",
		"DELETE FROM public.archive",
		"SELECT ARRAY(SELECT ROW(qty,total)::text FROM public.archive)"},
}

func overlapLog(t *testing.T, tag string, v any) {
	t.Helper()
	doc, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("encode %s receipt failed with %T", tag, err)
	}
	t.Logf("%s %s", tag, doc)
}

type overlapPlan struct {
	local, wide, first, second, except string
	mixed, restored                    bool
	phases                             int
}

func (p overlapPlan) feeds(major int, table string) []string {
	var feeds []string
	list := ""
	if major >= 15 {
		list = "+"
	}
	if table == overlapLines && p.first != "" {
		feeds = append(feeds, "ov_a:"+p.first+list)
		if p.second != "" {
			feeds = append(feeds, "ov_b:"+p.second+list)
		}
	}
	if (table == overlapLines || table == overlapLocal) && p.local != "" {
		feeds = append(feeds, "ov_local:"+p.local)
	}
	if p.mixed && table == overlapLocal {
		feeds = append(feeds, "ov_mix:U+s")
	}
	if p.wide != "" && p.except != table {
		feeds = append(feeds, "ov_wide:"+p.wide+"*")
	}
	return feeds
}

// Read expanded membership and check list presence separately. PG14 lacks prattrs,
// PG14-17 lack pubgencols and PG14-18 lack prexcept.
const overlapCatalog = `SELECT c.relkind='r' AND c.relpersistence='p' AND NOT c.relispartition,
  c.relreplident::text, a.attgenerated::text,
  ARRAY(SELECT concat(p.pubname, ':',
           CASE WHEN p.pubinsert THEN 'I' END, CASE WHEN p.pubupdate THEN 'U' END,
           CASE WHEN p.pubdelete THEN 'D' END, CASE WHEN p.pubtruncate THEN 'T' END,
           CASE WHEN to_jsonb(m)->>'prattrs' IS NOT NULL THEN '+' END,
           CASE WHEN to_jsonb(p)->>'pubgencols'='s' THEN 's' END,
           CASE WHEN p.puballtables THEN '*' END)
    FROM pg_catalog.pg_publication_tables v
    JOIN pg_catalog.pg_publication p ON p.pubname=v.pubname
    LEFT JOIN pg_catalog.pg_publication_rel m ON m.prpubid=p.oid AND m.prrelid=c.oid
    WHERE v.schemaname=n.nspname AND v.tablename=c.relname ORDER BY p.pubname::text COLLATE "C"),
  EXISTS (SELECT FROM pg_catalog.pg_publication_rel e
    JOIN pg_catalog.pg_publication p ON p.oid=e.prpubid
    WHERE p.pubname='ov_wide' AND e.prrelid=c.oid AND to_jsonb(e)->>'prexcept'='true')
FROM pg_catalog.pg_class c
JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
JOIN pg_catalog.pg_attribute a ON a.attrelid=c.oid AND a.attname='total' AND NOT a.attisdropped
WHERE c.oid=$1::text::regclass AND current_database()=$2`

type overlapWrite struct {
	Op, Code, Routine, Cause string
	Affected                 int64
	After                    []string
	Read                     bool
}

type overlapDB struct {
	PG                          int
	Phase, Table, Expected      string
	Identity, Kind              string
	Feeds                       []string
	Ordinary, Excluded, Catalog bool
	Writes                      []overlapWrite
	Matched                     bool
}

func (g *overlapDB) catalog(t *testing.T, d liveDB, p overlapPlan, tab overlapTable) {
	t.Helper()
	err := d.pool.QueryRow(d.ctx, overlapCatalog, tab.name, d.name).Scan(
		&g.Ordinary, &g.Identity, &g.Kind, &g.Feeds, &g.Excluded)
	if err != nil {
		t.Fatalf("PG%d %s %s catalog read %T %s", g.PG, g.Phase, tab.name, err, sqlState(err))
	}
	g.Catalog = g.Ordinary && g.Identity == tab.mode[:1] && g.Kind == tab.kind &&
		g.Excluded == (p.except == tab.name) && slices.Equal(g.Feeds, p.feeds(d.major, tab.name))
}

// A genuine refusal must come from the publisher for the operation and cause observed.
func (w *overlapWrite) refusal(err error) {
	w.Code = "non-pg"
	var pg *pgconn.PgError
	if !errors.As(err, &pg) {
		return
	}
	w.Code, w.Routine = pg.Code, pg.Routine
	msg, detail := strings.ToLower(pg.Message), strings.ToLower(pg.Detail)
	if pg.Routine != "CheckCmdReplicaIdentity" ||
		!strings.HasPrefix(msg, "cannot "+strings.ToLower(w.Op)+" ") {
		return
	}
	switch {
	case pg.Code == "42P10" && strings.Contains(detail, "replica identity") &&
		strings.Contains(detail, "column list"):
		w.Cause = "C"
	case pg.Code == "42P10" && strings.Contains(detail, "unpublished generated"):
		w.Cause = "G"
	case pg.Code == "55000" && strings.Contains(msg, "does not have a replica identity"):
		w.Cause = "M"
	}
}

func (g *overlapDB) write(d liveDB, op, stmt, read, cause string, after ...string) bool {
	tag, err := d.pool.Exec(d.ctx, stmt)
	w := overlapWrite{Op: op, Code: "ok", Cause: "-", Affected: tag.RowsAffected()}
	want := int64(1)
	if err != nil {
		w.refusal(err)
	}
	if cause != "-" {
		want = 0
	}
	w.Read = d.pool.QueryRow(d.ctx, read).Scan(&w.After) == nil
	g.Writes = append(g.Writes, w)
	return (err == nil) == (cause == "-") && w.Cause == cause && w.Affected == want &&
		w.Read && w.After != nil && slices.Equal(w.After, after)
}

// Each pair gives UPDATE then DELETE. C = explicit column list, G = omitted generated
// column, M = missing identity, - = success. INSERT must always succeed.
func (p overlapPlan) observe(t *testing.T, d liveDB, phase string, tab overlapTable,
	want string) bool {
	t.Helper()
	g := overlapDB{PG: d.major, Phase: phase, Table: tab.name, Expected: want}
	defer overlapLog(t, "OVERLAPDB", &g)
	g.catalog(t, d, p, tab)
	insert := g.write(d, "INSERT", tab.insert, tab.read, "-", "(5,10)")
	row := "(7,14)"
	if want[0] != '-' {
		row = "(5,10)"
	}
	update := g.write(d, "UPDATE", tab.update, tab.read, want[:1], row)
	var left []string
	if want[1] != '-' {
		left = []string{row}
	}
	del := g.write(d, "DELETE", tab.del, tab.read, want[1:], left...)
	g.Matched = g.Catalog && insert && update && del
	if !g.Matched {
		t.Errorf("PG%d %s %s publisher did not match %s", d.major, phase, tab.name, want)
	}
	return g.Matched
}

var overlapTerms = regexp.MustCompile(
	`\b(updates?|deletes?|inserts?|truncates?|column[ -]+lists?|generated)\b`)
var overlapMissing = regexp.MustCompile(`(?i)\b(keyless|(no|without|lacks?|lacking|missing)` +
	` (a |an |any |usable |valid )*(primary[ -]keys?|pks?|replica identity)|` +
	`(primary keys?|replica identity) (is |are )?(missing|absent))\b`)

func overlapCause(cause, want string) bool {
	var seq string
	for _, term := range overlapTerms.FindAllString(strings.ToLower(cause), -1) {
		seq += term[:1]
	}
	if strings.ContainsAny(seq, "it") || overlapMissing.MatchString(cause) {
		return false
	}
	if want == "CG" {
		// Each reason must accompany the right operation, in either reading order.
		return regexp.MustCompile(`^((uc|cu)(dg|gd)|(dg|gd)(uc|cu))$`).MatchString(seq)
	}
	return strings.Contains(seq, "u") == (want[0] != '-') &&
		strings.Contains(seq, "d") == (want[1] != '-') &&
		strings.Contains(seq, "c") == strings.Contains(want, "C") &&
		strings.Contains(seq, "g") == strings.Contains(want, "G")
}

type overlapAdvice struct {
	PG, Version               int
	Phase, Method             string
	Compared, Source, Refused bool
	Want                      Status
	Expected                  map[string]string
	U1                        Check
	Errors                    []string
}

// Isolate the registered check on each source. PG19 cannot make a same-major plan.
func (a *overlapAdvice) read(d liveDB, target Target) error {
	mode := pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}
	return pgx.BeginTxFunc(d.ctx, d.pool, mode, func(tx pgx.Tx) error {
		src, err := readSource(d.ctx, tx)
		if err != nil {
			return err
		}
		a.Version = src.versionNum
		a.Source = src.major == d.major && src.database == d.name
		count := 0
		for _, c := range checks() {
			if c.id == "U1" {
				count++
				a.U1, err = runOne(d.ctx, tx, c, input{src: src, target: target})
				if err != nil {
					return err
				}
			}
		}
		if count != 1 {
			return errors.New("expected one registered U1")
		}
		return nil
	})
}

func (a *overlapAdvice) compare() {
	u := a.U1
	if u.ID != "U1" || u.Status != a.Want || u.Total != len(a.Expected) ||
		len(u.Rows) != u.Total || u.SQLState != "" || u.Incomplete || len(u.Skipped) != 0 ||
		strings.TrimSpace(u.Title) == "" || strings.TrimSpace(u.Reason) == "" {
		a.Errors = append(a.Errors, "U1 status, count or completeness")
	}
	seen := map[string]bool{}
	for _, row := range u.Rows {
		table, mode := row["table"], row["replica_identity"]
		want, ok := a.Expected[table]
		if !ok || seen[table] {
			a.Errors = append(a.Errors, "unexpected or repeated table "+table)
		} else if want == "default" || want == "nothing" {
			if mode != want {
				a.Errors = append(a.Errors, "legacy mode "+table)
			}
		} else if mode != "full" || !overlapCause(row["cause"], want) {
			a.Errors = append(a.Errors, "FULL mode or cause "+table)
		}
		seen[table] = true
	}
	for table, want := range a.Expected {
		if !seen[table] {
			a.Errors = append(a.Errors, "missing "+table)
		}
		if len(want) == 2 && overlapMissing.MatchString(u.Title) {
			a.Errors = append(a.Errors, "misleading title for "+table)
		}
	}
}

func (a *overlapAdvice) finding(d liveDB, target Target) {
	r := Report{SourceMajor: d.major, Database: d.name, Target: target, Checks: []Check{a.U1}}
	fs := Findings(r)
	if a.Want == Pass && len(fs) == 0 {
		return
	}
	if a.Want == Pass || len(fs) != 1 {
		a.Errors = append(a.Errors, "finding count")
		return
	}
	f := fs[0]
	doc, err := json.Marshal(f.Detail["rows"])
	var rows []Row
	sev := "info"
	if a.Want == Block {
		sev = "warning"
	}
	if err != nil || json.Unmarshal(doc, &rows) != nil || !reflect.DeepEqual(rows, a.U1.Rows) ||
		f.Detail["check"] != "U1" || f.Detail["method"] != a.Method || f.Severity != sev ||
		f.Detail["total"] != len(a.Expected) || f.Recommendation != a.U1.Reason ||
		!strings.Contains(f.Title, a.U1.Title) || f.RecommendedSQL != "" || f.RollbackSQL != "" {
		a.Errors = append(a.Errors, "finding lost evidence")
	}
}

func (a *overlapAdvice) inspect(t *testing.T, d liveDB) {
	t.Helper()
	defer overlapLog(t, "OVERLAPU1", a)
	target := Target{Major: 19, Method: a.Method, Provider: "self-managed"}
	a.Want = Block
	if len(a.Expected) == 0 {
		a.Want = Pass
	} else if a.Method == PGUpgrade {
		a.Want = Warn
	}
	valid := target.Validate(d.major)
	a.Refused = errors.Is(valid, ErrInvalidTarget)
	if target.ValidateStatic() != nil || (d.major == 19 && !a.Refused) ||
		(d.major < 19 && valid != nil) {
		a.Errors = append(a.Errors, "target validation")
	}
	if err := a.read(d, target); err != nil || !a.Source {
		t.Fatalf("PG%d %s %s U1 source or read %T %s", a.PG, a.Phase, a.Method, err, sqlState(err))
	}
	if a.Compared {
		a.compare()
		if d.major < 19 {
			a.finding(d, target)
		}
	}
	if len(a.Errors) > 0 {
		t.Errorf("PG%d %s %s %v", a.PG, a.Phase, a.Method, a.Errors)
	}
}

func (p *overlapPlan) run(t *testing.T, d liveDB, name, lines, local, other string, ddl ...string) {
	t.Helper()
	d.exec(t, ddl...)
	d.exec(t, `TRUNCATE dispatch."Line Items", dispatch.totals, public.totals,
  public.notes, public.archive`)
	missing := "--"
	if p.wide != "" && !p.restored {
		missing = "-M"
	}
	writes := []string{lines, local, other, missing, missing}
	want := map[string]string{}
	ok := true
	for i, tab := range overlapTables {
		if p.restored {
			tab.mode = "full"
		}
		if tab.mode != "full" {
			want[tab.name] = tab.mode
		} else if writes[i] != "--" {
			want[tab.name] = writes[i]
		}
		if !p.observe(t, d, name, tab, writes[i]) {
			ok = false
		}
	}
	for _, method := range []string{PGUpgrade, Logical, BlueGreen} {
		a := overlapAdvice{PG: d.major, Phase: name, Method: method, Expected: want,
			Compared: ok, Errors: []string{}}
		a.inspect(t, d)
	}
	p.phases++
}

func (p *overlapPlan) direct(t *testing.T, d liveDB) {
	t.Helper()
	local := "CREATE PUBLICATION ov_local FOR TABLES IN SCHEMA dispatch WITH (publish='update')"
	a := `CREATE PUBLICATION ov_a FOR TABLE dispatch."Line Items" (qty) WITH (publish='insert')`
	b := `CREATE PUBLICATION ov_b FOR TABLE dispatch."Line Items" (total) WITH (publish='update')`
	u, both, del := "C-", "CC", "-C"
	if d.major == 14 {
		local = `CREATE PUBLICATION ov_local FOR TABLE dispatch."Line Items", dispatch.totals
  WITH (publish='update')`
		a = `CREATE PUBLICATION ov_a FOR TABLE dispatch."Line Items" WITH (publish='insert')`
		b = `CREATE PUBLICATION ov_b FOR TABLE dispatch."Line Items" WITH (publish='update')`
		u, both, del = "--", "--", "--"
	}
	here, pair, away := "--", "--", "--"
	if d.major >= 18 {
		here, pair, away = "G-", "GG", "-G"
	}
	p.run(t, d, "alone", "--", "--", "--")
	p.local = "U"
	p.run(t, d, "local", "--", here, "--", local)
	p.wide = "D"
	p.run(t, d, "broad", "--", pair, away,
		"CREATE PUBLICATION ov_wide FOR ALL TABLES WITH (publish='delete')")
	p.first = "I"
	p.run(t, d, "insert", "--", pair, away, a)
	p.first, p.second = "U", "U"
	p.run(t, d, "duplicate", u, pair, away, "ALTER PUBLICATION ov_a SET (publish='update')", b)
	p.second = "D"
	p.run(t, d, "split", both, pair, away, "ALTER PUBLICATION ov_b SET (publish='delete')")
	p.first = "I"
	p.run(t, d, "delete", del, pair, away, "ALTER PUBLICATION ov_a SET (publish='insert')")
	p.restored = true
	p.run(t, d, "full-only", del, pair, away, "ALTER TABLE public.notes REPLICA IDENTITY FULL",
		"ALTER TABLE public.archive REPLICA IDENTITY FULL")
	p.first, p.second = "", ""
	p.run(t, d, "no-lists", "--", pair, away, "DROP PUBLICATION ov_a, ov_b")
}

func (p *overlapPlan) generated(t *testing.T, d liveDB) {
	t.Helper()
	p.local = "Us"
	p.run(t, d, "local-stored", "--", "-G", "-G",
		"ALTER PUBLICATION ov_local SET (publish='update', publish_generated_columns=stored)")
	p.mixed = true
	p.run(t, d, "mixed", "--", "CG", "-G", `CREATE PUBLICATION ov_mix
  FOR TABLE dispatch.totals (qty) WITH (publish='update', publish_generated_columns=stored)`)
	p.mixed, p.wide = false, "Ds"
	p.run(t, d, "wide-stored", "--", "--", "--", "DROP PUBLICATION ov_mix",
		"ALTER PUBLICATION ov_wide SET (publish='delete', publish_generated_columns=stored)")
	if d.major == 19 {
		p.except, p.wide = overlapLocal, "D"
		p.run(t, d, "except", "--", "--", "-G", "DROP PUBLICATION ov_wide",
			`CREATE PUBLICATION ov_wide FOR ALL TABLES EXCEPT (TABLE dispatch.totals)
  WITH (publish='delete')`)
		p.local = "U"
		p.run(t, d, "except-local", "--", "G-", "-G",
			"ALTER PUBLICATION ov_local SET (publish='update', publish_generated_columns=none)")
		p.except = overlapOther
		p.run(t, d, "except-other", "--", "GG", "--", "DROP PUBLICATION ov_wide",
			`CREATE PUBLICATION ov_wide FOR ALL TABLES EXCEPT (TABLE public.totals)
  WITH (publish='delete')`)
	}
}

func (p *overlapPlan) finish(t *testing.T, d liveDB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	_, drop := d.pool.Exec(ctx, overlapDrop)
	var left int
	read := d.pool.QueryRow(ctx, "SELECT count(*) FROM pg_catalog.pg_publication").Scan(&left)
	ok := drop == nil && read == nil && left == 0
	overlapLog(t, "OVERLAPEND", map[string]any{"PG": d.major, "Phases": p.phases,
		"Remaining": left, "Clean": ok})
	if !ok {
		t.Errorf("PG%d cleanup drop %T read %T remaining %d", d.major, drop, read, left)
	}
}

// Serial transitions on a fresh database. No concurrent or nil input to this comparison.
func TestPG19PublicationOverlap(t *testing.T) {
	d := newDB(t, "")
	var ready bool
	const q = `SELECT current_database()=$1 AND NOT pg_is_in_recovery()
  AND NOT EXISTS (SELECT FROM pg_catalog.pg_publication)`
	err := d.pool.QueryRow(d.ctx, q, d.name).Scan(&ready)
	if err != nil || !ready || d.major < 14 || d.major > 19 {
		t.Fatalf("expected fresh PG14-19 primary, PG%d %T", d.major, err)
	}
	p := overlapPlan{}
	defer p.finish(t, d)
	d.exec(t, "CREATE SCHEMA dispatch", `CREATE TABLE dispatch."Line Items" (qty int, total int)`,
		`ALTER TABLE dispatch."Line Items" REPLICA IDENTITY FULL`,
		"CREATE TABLE dispatch.totals (qty int, total int GENERATED ALWAYS AS (qty*2) STORED)",
		"CREATE TABLE public.totals (qty int, total int GENERATED ALWAYS AS (qty*2) STORED)",
		"ALTER TABLE dispatch.totals REPLICA IDENTITY FULL",
		"ALTER TABLE public.totals REPLICA IDENTITY FULL",
		"CREATE TABLE public.notes (qty int, total int)",
		"CREATE TABLE public.archive (qty int, total int)",
		"ALTER TABLE public.archive REPLICA IDENTITY NOTHING")
	p.direct(t, d)
	if d.major >= 18 {
		p.generated(t, d)
	}
	p.local, p.wide, p.except = "", "", ""
	p.run(t, d, "recovered", "--", "--", "--", "DROP PUBLICATION ov_local, ov_wide")
}
