package upgradecheck

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const generatedSales = "public.generated_sales"

type generatedPhase struct {
	name, kind, actions, policy, blocked, ddl string
}

// Expected local writes are pinned to publisher behavior, independent of U1.
// No publication column lists, subscriptions, receivers or replication workers.
func generatedPhases(major int) []generatedPhase {
	const create = "CREATE PUBLICATION generated_feed FOR TABLE public.generated_sales"
	const drop = "DROP PUBLICATION generated_feed"
	const insert = "ALTER PUBLICATION generated_feed SET (publish='insert')"
	const enable = "ALTER PUBLICATION generated_feed SET (publish_generated_columns=stored)"
	policy, both, update, del := "", "", "", ""
	if major >= 18 {
		policy, both, update, del = "n", "UD", "U", "D"
	}
	phases := []generatedPhase{
		{"stored-alone", "s", "", "", "", ""},
		{"stored-default", "s", "IUDT", policy, both, create},
		{"stored-update", "s", "U", policy, update,
			"ALTER PUBLICATION generated_feed SET (publish='update')"},
		{"stored-delete", "s", "D", policy, del,
			"ALTER PUBLICATION generated_feed SET (publish='delete')"},
		{"stored-insert", "s", "I", policy, "", insert},
	}
	if major >= 18 {
		phases = append(phases, generatedPhase{"stored-enabled", "s", "IUDT", "s", "",
			"ALTER PUBLICATION generated_feed SET (publish='insert,update,delete,truncate'," +
				" publish_generated_columns=stored)"})
	}
	phases = append(phases, generatedPhase{"stored-dropped", "s", "", "", "", drop})
	if major >= 18 {
		phases = append(phases,
			generatedPhase{"virtual-alone", "v", "", "", "",
				`ALTER TABLE public.generated_sales DROP COLUMN gross,
  ADD COLUMN gross integer GENERATED ALWAYS AS (net * 2) VIRTUAL`},
			generatedPhase{"virtual-default", "v", "IUDT", "n", "UD", create},
			generatedPhase{"virtual-enabled", "v", "IUDT", "s", "UD", enable},
			generatedPhase{"virtual-insert", "v", "I", "s", "", insert},
			generatedPhase{"virtual-dropped", "v", "", "", "", drop})
	}
	return phases
}

func generatedLog(t *testing.T, tag string, receipt any) {
	t.Helper()
	data, err := json.Marshal(receipt)
	if err != nil {
		t.Fatalf("marshal %s failed with %T", tag, err)
	}
	t.Logf("%s %s", tag, data)
}

type generatedWrite struct {
	Op, Code, Routine string
	Affected          int64
	GeneratedDetail   bool
	Read              bool
	After             []string
}

type generatedDB struct {
	PG, Version, Publications                     int
	Phase, Table, Identity, Kind, Actions, Policy string
	Feed, ExpectedBlocked                         string
	Ordinary, NoList, NoFilter, Empty, Matched    bool
	Writes                                        []generatedWrite
}

func (g *generatedDB) catalog(t *testing.T, d liveDB, p generatedPhase) bool {
	t.Helper()
	const q = `SELECT current_setting('server_version_num')::int,
  (SELECT count(*) FROM pg_catalog.pg_publication),
  c.relkind='r' AND c.relpersistence='p' AND NOT c.relispartition,
  c.relreplident::text, a.attgenerated::text, coalesce(f.pubname::text, ''),
  concat(CASE WHEN f.pubinsert THEN 'I' END, CASE WHEN f.pubupdate THEN 'U' END,
         CASE WHEN f.pubdelete THEN 'D' END, CASE WHEN f.pubtruncate THEN 'T' END),
  coalesce(to_jsonb(f)->>'pubgencols', ''),
  to_jsonb(m)->>'prattrs' IS NULL, to_jsonb(m)->>'prqual' IS NULL,
  NOT EXISTS (SELECT FROM public.generated_sales)
FROM pg_catalog.pg_class c
JOIN pg_catalog.pg_attribute a ON a.attrelid=c.oid
LEFT JOIN pg_catalog.pg_publication_rel m ON m.prrelid=c.oid
LEFT JOIN pg_catalog.pg_publication f ON f.oid=m.prpubid
WHERE c.oid='public.generated_sales'::regclass AND a.attname='gross'
  AND a.attnum>0 AND NOT a.attisdropped AND current_database()=$1`
	err := d.pool.QueryRow(d.ctx, q, d.name).Scan(&g.Version, &g.Publications,
		&g.Ordinary, &g.Identity, &g.Kind, &g.Feed, &g.Actions, &g.Policy,
		&g.NoList, &g.NoFilter, &g.Empty)
	if err != nil {
		t.Fatalf("PG%d %s catalog read failed with %T %s", d.major, p.name, err, sqlState(err))
	}
	feed, n := "", 0
	if p.actions != "" {
		feed, n = "generated_feed", 1
	}
	return g.Version/10000 == d.major && g.Ordinary && g.Identity == "f" &&
		g.Kind == p.kind && g.Feed == feed && g.Publications == n && g.Actions == p.actions &&
		g.Policy == p.policy && g.NoList && g.NoFilter && g.Empty
}

// Each Exec commits independently. Always read every row, including after a rejected command.
func (g *generatedDB) write(d liveDB, op, query string, denied bool, after ...string) bool {
	tag, err := d.pool.Exec(d.ctx, query)
	w := generatedWrite{Op: op, Code: "ok", Affected: tag.RowsAffected()}
	if err != nil {
		w.Code = "non-pg"
		var pg *pgconn.PgError
		if errors.As(err, &pg) {
			w.Code, w.Routine = pg.Code, pg.Routine
			w.GeneratedDetail = strings.Contains(strings.ToLower(pg.Detail), "generated")
		}
	}
	const read = `SELECT ARRAY(SELECT ROW(net, gross)::text
  FROM public.generated_sales ORDER BY net, gross)`
	w.Read = d.pool.QueryRow(d.ctx, read).Scan(&w.After) == nil
	g.Writes = append(g.Writes, w)
	ok := w.Code == "ok" && w.Affected == 1
	if denied {
		ok = w.Code == "42P10" && w.Affected == 0 && w.GeneratedDetail &&
			w.Routine == "CheckCmdReplicaIdentity"
	}
	return ok && w.Read && w.After != nil && slices.Equal(w.After, after)
}

func (p generatedPhase) observe(t *testing.T, d liveDB) bool {
	t.Helper()
	g := generatedDB{PG: d.major, Phase: p.name, Table: generatedSales, ExpectedBlocked: p.blocked}
	defer generatedLog(t, "GENERATEDDB", &g)
	if p.ddl != "" {
		d.exec(t, p.ddl)
	}
	d.exec(t, "TRUNCATE public.generated_sales")
	catalog := g.catalog(t, d, p)
	insert := g.write(d, "INSERT", "INSERT INTO public.generated_sales(net) VALUES (7)",
		false, "(7,14)")
	denyUpdate := strings.Contains(p.blocked, "U")
	row := "(9,18)"
	if denyUpdate {
		row = "(7,14)"
	}
	update := g.write(d, "UPDATE", "UPDATE public.generated_sales SET net=9 WHERE net=7",
		denyUpdate, row)
	denyDelete := strings.Contains(p.blocked, "D")
	var remaining []string
	if denyDelete {
		remaining = []string{row}
	}
	del := g.write(d, "DELETE", "DELETE FROM public.generated_sales", denyDelete, remaining...)
	g.Matched = catalog && insert && update && del
	if !g.Matched {
		t.Errorf("PG%d %s publisher diverged from expected catalog or DML", d.major, p.name)
	}
	return g.Matched
}

type generatedAdvice struct {
	PG                                int
	Phase, Method, ExpectedBlocked    string
	Direct, Refused, Source, Compared bool
	Want                              Status
	U1                                Check
	Errors                            []string
}

// PG19 cannot plan an upgrade to itself. Exercise only the registered U1 check on the
// real PG19 source, independently of checking the public entry point's refusal.
func (a *generatedAdvice) direct(d liveDB, target Target) error {
	mode := pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}
	return pgx.BeginTxFunc(d.ctx, d.pool, mode, func(tx pgx.Tx) error {
		src, err := readSource(d.ctx, tx)
		if err != nil {
			return err
		}
		a.Source = src.database == d.name && src.major == d.major
		for _, c := range checks() {
			if c.id == "U1" {
				a.U1, err = runOne(d.ctx, tx, c, input{src: src, target: target})
				return err
			}
		}
		return errors.New("U1 was not registered")
	})
}

func (a *generatedAdvice) read(d liveDB) {
	target := Target{Major: 19, Method: a.Method, Provider: "self-managed"}
	r, err := Run(d.ctx, d.pool, target, Options{})
	if a.Direct {
		a.Refused = target.ValidateStatic() == nil && errors.Is(err, ErrInvalidTarget) &&
			reflect.DeepEqual(r, Report{})
		if !a.Refused {
			a.Errors = append(a.Errors, "same-major refusal")
		}
		err = a.direct(d, target)
	} else {
		a.Source = r.SourceMajor == d.major && r.Database == d.name && r.Target == target
		a.U1, _ = r.Check("U1")
	}
	if err != nil || !a.Source {
		a.Errors = append(a.Errors, "source or check read "+sqlState(err))
	}
}

func (a *generatedAdvice) compare() {
	u := a.U1
	n := 0
	if a.ExpectedBlocked != "" {
		n = 1
	}
	if u.ID != "U1" || u.Status != a.Want || u.Total != n || len(u.Rows) != n ||
		u.SQLState != "" || u.Incomplete || len(u.Skipped) != 0 ||
		strings.TrimSpace(u.Reason) == "" {
		a.Errors = append(a.Errors, "U1 verdict or evidence count")
	}
	if n == 0 || len(u.Rows) != 1 {
		return
	}
	row := u.Rows[0]
	if row["table"] != generatedSales || row["replica_identity"] != "full" {
		a.Errors = append(a.Errors, "qualified table and FULL identity")
	}
	cause := strings.ToLower(row["cause"])
	if !strings.Contains(cause, "generated") ||
		strings.Contains(cause, "update") != strings.Contains(a.ExpectedBlocked, "U") ||
		strings.Contains(cause, "delete") != strings.Contains(a.ExpectedBlocked, "D") {
		a.Errors = append(a.Errors, "generated column and exact affected operations in cause")
	}
}

func (p generatedPhase) inspect(t *testing.T, d liveDB, method string, observed bool) {
	t.Helper()
	a := generatedAdvice{PG: d.major, Phase: p.name, Method: method, Direct: d.major == 19,
		ExpectedBlocked: p.blocked, Compared: observed, Want: Pass, Errors: []string{}}
	if p.blocked != "" {
		a.Want = Block
		if method == PGUpgrade {
			a.Want = Warn
		}
	}
	a.read(d)
	if observed {
		a.compare()
	}
	generatedLog(t, "GENERATEDU1", a)
	if len(a.Errors) > 0 {
		t.Errorf("PG%d %s %s advice mismatch %v", d.major, p.name, method, a.Errors)
	}
}

func generatedCleanup(t *testing.T, d liveDB, count *int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	_, drop := d.pool.Exec(ctx, "DROP PUBLICATION IF EXISTS generated_feed")
	var left int
	read := d.pool.QueryRow(ctx, "SELECT count(*) FROM pg_catalog.pg_publication").Scan(&left)
	ok := drop == nil && read == nil && left == 0
	generatedLog(t, "GENERATEDEND", struct {
		PG, Phases, Remaining int
		Clean                 bool
	}{d.major, *count, left, ok})
	if !ok {
		t.Errorf("PG%d cleanup failed, drop %T read %T remaining %d", d.major, drop, read, left)
	}
}

// Serial by design. Each phase changes the preceding phase's publication in one disposable DB.
// No concurrent callers or nil API inputs apply to this publisher behavior comparison.
func TestPG19GeneratedPublication(t *testing.T) {
	d := newDB(t, "")
	const ready = `SELECT current_database()=$1 AND NOT pg_is_in_recovery()
  AND NOT EXISTS (SELECT FROM pg_catalog.pg_publication)`
	var empty bool
	err := d.pool.QueryRow(d.ctx, ready, d.name).Scan(&empty)
	if err != nil || !empty || d.major < 14 || d.major > 19 {
		t.Fatalf("expected empty disposable PG14-19 primary, PG%d got %T", d.major, err)
	}
	count := 0
	defer generatedCleanup(t, d, &count)
	d.exec(t, `CREATE TABLE public.generated_sales (
  net integer NOT NULL, gross integer GENERATED ALWAYS AS (net * 2) STORED)`,
		"ALTER TABLE public.generated_sales REPLICA IDENTITY FULL")
	for _, phase := range generatedPhases(d.major) {
		observed := phase.observe(t, d)
		for _, method := range []string{PGUpgrade, Logical, BlueGreen} {
			phase.inspect(t, d, method, observed)
		}
		count++
	}
}
