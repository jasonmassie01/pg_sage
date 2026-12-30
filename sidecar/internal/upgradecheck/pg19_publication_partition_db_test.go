package upgradecheck

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

type partitionPhase struct {
	name, members string
	ops           [3]string
	ddl           []string
}

// Each member names its publication, routing (R or L), operations and table.
// An asterisk indicates a list. An exclamation mark denotes an excluded root.
func partitionPhases(major int) []partitionPhase {
	const create = `CREATE PUBLICATION parcels FOR TABLE public.parcel_tree
WITH (publish='update,delete', publish_via_partition_root=false)`
	const viaRoot = "ALTER PUBLICATION parcels SET (publish_via_partition_root=true)"
	const viaLeaf = "ALTER PUBLICATION parcels SET (publish_via_partition_root=false)"
	const members = "ALTER PUBLICATION parcels SET TABLE "
	const del = "ALTER PUBLICATION parcels SET (publish='delete')"
	const upd = "ALTER PUBLICATION parcels SET (publish='update')"
	const remove = "DROP PUBLICATION parcels"
	none := [3]string{}
	steps := []partitionPhase{
		{"absent", "", none, nil},
		{"parent-no-list", "parcels/LUD/tree", none, []string{create}},
	}
	if major == 14 {
		return append(steps,
			partitionPhase{"route-root", "parcels/RUD/tree", none, []string{viaRoot}},
			partitionPhase{"branch", "parcels/RU/pair", none,
				[]string{upd, members + "public.parcel_pair"}},
			partitionPhase{"single", "parcels/LD/b", none,
				[]string{viaLeaf, del, members + `"South Hub".bin`}},
			partitionPhase{"restored", "", none, []string{remove}})
	}
	const rootLeaf = members + "public.parcel_tree, public.bin (amount)"
	const branch = members + "public.parcel_pair (amount), public.bin"
	const root = members + "public.parcel_tree (amount), public.parcel_pair, public.bin"
	steps = append(steps,
		partitionPhase{"leaf-wins", "parcels/LUD/tree parcels/LUD/a*", [3]string{"UD"},
			[]string{rootLeaf}},
		partitionPhase{"root-wins", "parcels/RUD/tree parcels/RUD/a*", none, []string{viaRoot}},
		partitionPhase{"single", "parcels/RD/b*", [3]string{"", "D"},
			[]string{del, members + `"South Hub".bin (amount)`}},
		partitionPhase{"branch", "parcels/RU/pair* parcels/RU/a", [3]string{"U", "U"},
			[]string{upd, branch}},
		partitionPhase{"hidden-branch", "parcels/RU/tree parcels/RU/pair* parcels/RU/a", none,
			[]string{"ALTER PUBLICATION parcels ADD TABLE public.parcel_tree"}},
		partitionPhase{"listed-root", "parcels/RU/tree* parcels/RU/pair parcels/RU/a",
			[3]string{"U", "U", "U"}, []string{root}})
	steps = append(steps, partitionOverlaps(major)...)
	const prepare = `CREATE PUBLICATION parcels FOR TABLE public.parcel_tree, public.depot (amount)
WITH (publish='update', publish_via_partition_root=true)`
	return append(steps, partitionPhase{"attached", "parcels/RU/tree parcels/RU/c*", none,
		[]string{prepare}})
}

func partitionOverlaps(major int) []partitionPhase {
	const dup = `CREATE PUBLICATION repeated FOR TABLE public.bin (amount)
WITH (publish='update', publish_via_partition_root=true)`
	const second = `CREATE PUBLICATION removal FOR TABLE "South Hub".bin (region, lane, amount)
WITH (publish='delete', publish_via_partition_root=false)`
	const extra = " repeated/RU/a* removal/LD/b*"
	const insert = "parcels/RI/tree* parcels/RI/pair parcels/RI/a"
	none := [3]string{}
	steps := []partitionPhase{
		{"overlap", "parcels/RU/tree* parcels/RU/pair parcels/RU/a" + extra,
			[3]string{"U", "UD", "U"}, []string{dup, second}},
		{"split", insert + extra, [3]string{"U", "D"},
			[]string{"ALTER PUBLICATION parcels SET (publish='insert')"}},
		{"insert-only", insert, none, []string{"DROP PUBLICATION repeated, removal"}},
		{"root-delete", "parcels/RD/tree* parcels/RD/pair parcels/RD/a",
			[3]string{"D", "D", "D"}, []string{"ALTER PUBLICATION parcels SET (publish='delete')"}},
		{"restored", "", none, []string{"DROP PUBLICATION parcels"}},
	}
	if major != 19 {
		return steps
	}
	// Unpublished stored values would cause rejections if EXCEPT were ignored.
	const stored = `ALTER TABLE public.parcel_tree ADD COLUMN gross integer
GENERATED ALWAYS AS (amount * 2) STORED`
	const exclude = `CREATE PUBLICATION elsewhere FOR ALL TABLES EXCEPT (TABLE public.parcel_tree)
WITH (publish='update,delete', publish_via_partition_root=true)`
	const direct = `CREATE PUBLICATION repeated FOR TABLE "South Hub".bin (amount)
WITH (publish='update', publish_generated_columns=stored)`
	return append(steps,
		partitionPhase{"except-root", "elsewhere/RUD/tree!", none, []string{stored, exclude}},
		partitionPhase{"except-plus", "elsewhere/RUD/tree! repeated/LU/b*", [3]string{"", "U"},
			[]string{direct}},
		partitionPhase{"except-leaves", "elsewhere/LUD/tree!", none,
			[]string{"DROP PUBLICATION repeated",
				"ALTER PUBLICATION elsewhere SET (publish_via_partition_root=false)"}},
		partitionPhase{"except-dropped", "", none, []string{"DROP PUBLICATION elsewhere",
			"ALTER TABLE public.parcel_tree DROP COLUMN gross"}})
}

func partitionSetup(t *testing.T, d liveDB) {
	t.Helper()
	pubDDL(t, d, "tree", `CREATE SCHEMA "South Hub"`,
		`CREATE TABLE public.parcel_tree (region int, lane int, amount int)
PARTITION BY LIST (region)`,
		`CREATE TABLE public.parcel_pair PARTITION OF public.parcel_tree
FOR VALUES IN (1) PARTITION BY LIST (lane)`,
		"CREATE TABLE public.bin PARTITION OF public.parcel_pair FOR VALUES IN (11)",
		`CREATE TABLE "South Hub".bin PARTITION OF public.parcel_pair FOR VALUES IN (12)`,
		"CREATE TABLE public.depot PARTITION OF public.parcel_tree FOR VALUES IN (2)",
		"ALTER TABLE ONLY public.parcel_tree REPLICA IDENTITY FULL",
		"ALTER TABLE ONLY public.parcel_pair REPLICA IDENTITY FULL",
		"ALTER TABLE public.bin REPLICA IDENTITY FULL",
		`ALTER TABLE "South Hub".bin REPLICA IDENTITY FULL`,
		"ALTER TABLE public.depot REPLICA IDENTITY FULL")
	const invalid = `CREATE PUBLICATION invalid_route FOR TABLE public.parcel_tree (amount)
WITH (publish='update', publish_via_partition_root=false)`
	_, err := d.pool.Exec(d.ctx, invalid)
	var pg *pgconn.PgError
	code := "22023"
	if d.major == 14 {
		code = "42601"
	}
	if !errors.As(err, &pg) || pg.Code != code ||
		d.major >= 15 && !strings.Contains(pg.Detail, "publish_via_partition_root") {
		t.Fatalf("PG%d expected rejected parent list %s, got %T %s",
			d.major, code, err, sqlState(err))
	}
	t.Logf("PG%d rejected parent list with routing off, SQLSTATE %s", d.major, code)
}

func partitionMembers(t *testing.T, d liveDB) []string {
	t.Helper()
	const q = `SELECT count(*)=5 AND count(*) FILTER (WHERE c.relkind='r')=3
  AND bool_and(c.relreplident='f' AND c.relpersistence='p'),
  ARRAY(SELECT concat(p.pubname, '/', CASE WHEN p.pubviaroot THEN 'R' ELSE 'L' END,
    CASE WHEN p.pubinsert THEN 'I' END, CASE WHEN p.pubupdate THEN 'U' END,
    CASE WHEN p.pubdelete THEN 'D' END, CASE WHEN p.pubtruncate THEN 'T' END, '/',
    CASE m.prrelid
      WHEN 'public.parcel_tree'::regclass THEN 'tree'
      WHEN 'public.parcel_pair'::regclass THEN 'pair'
      WHEN 'public.bin'::regclass THEN 'a'
      WHEN '"South Hub".bin'::regclass THEN 'b'
      WHEN 'public.depot'::regclass THEN 'c'
      ELSE '?' END,
    CASE WHEN to_jsonb(m)->>'prattrs' IS NOT NULL THEN '*' END,
    CASE WHEN p.puballtables AND to_jsonb(m)->>'prexcept'='true' THEN '!' END)
  FROM pg_catalog.pg_publication p
  LEFT JOIN pg_catalog.pg_publication_rel m ON m.prpubid=p.oid)
FROM pg_catalog.pg_class c WHERE c.oid IN ('public.parcel_tree'::regclass,
  'public.parcel_pair'::regclass, 'public.bin'::regclass,
  '"South Hub".bin'::regclass, 'public.depot'::regclass)`
	var full bool
	var got []string
	err := d.pool.QueryRow(d.ctx, q).Scan(&full, &got)
	if err != nil || !full || got == nil {
		t.Fatalf("PG%d tree or publication membership, full=%t %T %s",
			d.major, full, err, sqlState(err))
	}
	slices.Sort(got)
	return got
}

type partitionLeaf struct {
	name               string
	region, lane       int
	leafUp, leafDelete string
	rootUp, rootDelete string
}

func partitionLeaves() []partitionLeaf {
	const update = "UPDATE public.parcel_tree SET amount=20 WHERE "
	const del = "DELETE FROM public.parcel_tree WHERE "
	const a = "region=1 AND lane=11"
	const b = "region=1 AND lane=12"
	const c = "region=2 AND lane=21"
	return []partitionLeaf{
		{"public.bin", 1, 11, "UPDATE public.bin SET amount=20", "DELETE FROM public.bin",
			update + a, del + a},
		{`"South Hub".bin`, 1, 12,
			`UPDATE "South Hub".bin SET amount=20`, `DELETE FROM "South Hub".bin`,
			update + b, del + b},
		{"public.depot", 2, 21, "UPDATE public.depot SET amount=20", "DELETE FROM public.depot",
			update + c, del + c},
	}
}

type partitionWrite struct {
	Leaf, Path, Op, Code    string
	Affected, Rows, Matched int64
	Amount                  int
}

type partitionDB struct {
	PG                 int
	Phase              string
	Members            []string
	Expected, Observed map[string]string
	Writes             []partitionWrite
}

// One row in the entire tree. Verify its exact destination and values after every statement.
func (r *partitionDB) write(t *testing.T, d liveDB, leaf partitionLeaf, path, op, q string,
	before, after int) int {
	t.Helper()
	var args []any
	if op == "INSERT" {
		args = []any{leaf.region, leaf.lane}
	}
	tag, err := d.pool.Exec(d.ctx, q, args...)
	w := partitionWrite{Leaf: leaf.name, Path: path, Op: op, Code: "ok",
		Affected: tag.RowsAffected(), Amount: after}
	if err != nil {
		var pg *pgconn.PgError
		if op == "INSERT" || !errors.As(err, &pg) || pg.Code != "42P10" ||
			pg.Routine != "CheckCmdReplicaIdentity" ||
			!strings.Contains(strings.ToLower(pg.Detail), "column list") ||
			!strings.Contains(strings.ToLower(pg.Detail), "replica identity") ||
			!strings.Contains(strings.ToUpper(pg.Message), op) || w.Affected != 0 {
			t.Fatalf("PG%d %s %s %s %s unexpected result %T %s",
				d.major, r.Phase, leaf.name, path, op, err, sqlState(err))
		}
		w.Code, w.Amount = pg.Code, before
	} else if w.Affected != 1 {
		t.Fatalf("PG%d %s %s %s %s affected %d, want 1",
			d.major, r.Phase, leaf.name, path, op, w.Affected)
	}
	const read = `SELECT count(*), count(*) FILTER (WHERE src=$1::text::regclass
  AND region=$2 AND lane=$3 AND amount=$4) FROM (
    SELECT tableoid AS src, region, lane, amount FROM public.bin UNION ALL
    SELECT tableoid, region, lane, amount FROM "South Hub".bin UNION ALL
    SELECT tableoid, region, lane, amount FROM public.depot) leaves`
	err = d.pool.QueryRow(d.ctx, read, leaf.name, leaf.region, leaf.lane, w.Amount).
		Scan(&w.Rows, &w.Matched)
	r.Writes = append(r.Writes, w)
	want := int64(1)
	if w.Amount == 0 {
		want = 0
	}
	if err != nil || w.Rows != want || w.Matched != want {
		t.Fatalf("PG%d %s after %+v want %d exact rows, %T", d.major, r.Phase, w, want, err)
	}
	return w.Amount
}

func (r *partitionDB) probe(t *testing.T, d liveDB, leaf partitionLeaf, path string) string {
	t.Helper()
	insert := "INSERT INTO public.parcel_tree(region, lane, amount) VALUES ($1, $2, 10)"
	up, del := leaf.leafUp, leaf.leafDelete
	if path == "root" {
		up, del = leaf.rootUp, leaf.rootDelete
	} else if path == "depot" {
		insert = "INSERT INTO public.depot(region, lane, amount) VALUES ($1, $2, 10)"
	}
	start := r.write(t, d, leaf, path, "INSERT", insert, 0, 10)
	end := r.write(t, d, leaf, path, "UPDATE", up, start, 20)
	left := r.write(t, d, leaf, path, "DELETE", del, end, 0)
	rejected := ""
	if end == start {
		rejected = "U"
	}
	if left != 0 {
		rejected += "D"
		if path == "depot" {
			t.Fatal("unexpected DELETE rejection during UPDATE-only detach")
		}
		pubDDL(t, d, "reset rejected row", "TRUNCATE public.parcel_tree")
	}
	return rejected
}

func (p partitionPhase) observe(t *testing.T, d liveDB) map[string]string {
	t.Helper()
	pubDDL(t, d, p.name, p.ddl...)
	r := partitionDB{PG: d.major, Phase: p.name, Members: partitionMembers(t, d),
		Expected: map[string]string{}, Observed: map[string]string{}}
	defer pubLog(t, "PARTITIONDB", &r)
	want := strings.Fields(p.members)
	slices.Sort(want)
	if !slices.Equal(r.Members, want) {
		t.Fatalf("PG%d %s publication membership %v, want %v", d.major, p.name, r.Members, want)
	}
	for i, leaf := range partitionLeaves() {
		if p.ops[i] != "" {
			r.Expected[leaf.name] = p.ops[i]
		}
		direct := r.probe(t, d, leaf, "leaf")
		parent := r.probe(t, d, leaf, "root")
		if direct != parent {
			t.Errorf("PG%d %s %s leaf %q and root %q disagree",
				d.major, p.name, leaf.name, direct, parent)
		}
		if direct != "" {
			r.Observed[leaf.name] = direct
		}
	}
	if !maps.Equal(r.Expected, r.Observed) || len(r.Writes) != 18 {
		t.Errorf("PG%d %s measured %v, expected %v", d.major, p.name, r.Observed, r.Expected)
	}
	return r.Observed
}

type partitionAdvice struct {
	PG            int
	Phase, Method string
	Observed      map[string]string
	Want          Status
	U1            Check
	Severity      string
	Errors        []string
}

func (a *partitionAdvice) compare() {
	u, n := a.U1, len(a.Observed)
	if u.ID != "U1" || u.Status != a.Want || u.Incomplete || u.SQLState != "" ||
		len(u.Skipped) != 0 || u.Total != n || len(u.Rows) != n ||
		strings.TrimSpace(u.Reason) == "" {
		a.Errors = append(a.Errors, "verdict or total")
	}
	seen := make(map[string]bool)
	for _, row := range u.Rows {
		name := row["table"]
		ops := a.Observed[name]
		if ops == "" || seen[name] || row["replica_identity"] != "full" {
			a.Errors = append(a.Errors, "unexpected leaf, duplicate or wrong identity "+name)
		}
		seen[name] = true
		cause := strings.ToLower(row["cause"])
		if !strings.Contains(cause, "column list") || strings.Contains(cause, "generated") ||
			strings.Contains(cause, "insert") ||
			strings.Contains(cause, "update") != strings.Contains(ops, "U") ||
			strings.Contains(cause, "delete") != strings.Contains(ops, "D") {
			a.Errors = append(a.Errors, "column list or operation "+name)
		}
	}
	for name := range a.Observed {
		if !seen[name] {
			a.Errors = append(a.Errors, "missing leaf "+name)
		}
	}
}

// Exercise only the registered U1 in a fresh read-only snapshot, including PG19.
// The one-check report exercises finding conversion without requesting an upgrade.
func (p partitionPhase) inspect(t *testing.T, d liveDB, method string, observed map[string]string) {
	t.Helper()
	a := partitionAdvice{PG: d.major, Phase: p.name, Method: method, Observed: observed,
		Want: Pass, Errors: []string{}}
	if len(observed) > 0 {
		a.Want = Block
		if method == PGUpgrade {
			a.Want = Warn
		}
	}
	target := Target{Major: 19, Method: method, Provider: "self-managed"}
	var snapshot generatedAdvice
	err := snapshot.direct(d, target)
	if err != nil || !snapshot.Source {
		t.Fatalf("PG%d %s %s direct U1 source=%t %T %s",
			d.major, p.name, method, snapshot.Source, err, sqlState(err))
	}
	a.U1 = snapshot.U1
	a.compare()
	r := Report{SourceMajor: d.major, Database: d.name, Target: target, Checks: []Check{a.U1}}
	findings := Findings(r)
	if len(findings) == 1 {
		a.Severity = findings[0].Severity
	}
	risk := ""
	if len(observed) != 0 {
		risk = "partition"
	}
	judgePublicationFinding(t, r, a.U1, risk)
	pubLog(t, "PARTITIONU1", a)
	if len(a.Errors) > 0 {
		t.Errorf("PG%d %s %s %v", d.major, p.name, method, a.Errors)
	}
}

func partitionFinish(t *testing.T, d liveDB, count *int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	const q = "DROP PUBLICATION IF EXISTS invalid_route, parcels, repeated, removal, elsewhere"
	_, drop := d.pool.Exec(ctx, q)
	var left int
	read := d.pool.QueryRow(ctx, "SELECT count(*) FROM pg_catalog.pg_publication").Scan(&left)
	ok := drop == nil && read == nil && left == 0
	pubLog(t, "PARTITIONEND", struct {
		PG, Phases, Remaining int
		Clean                 bool
	}{d.major, *count, left, ok})
	if !ok {
		t.Errorf("PG%d cleanup failed, drop %T read %T remaining %d", d.major, drop, read, left)
	}
}

func partitionDepot(t *testing.T, d liveDB, phase string, count *int) {
	t.Helper()
	const q = `SELECT COALESCE((SELECT inhdetachpending::text FROM pg_catalog.pg_inherits
  WHERE inhrelid='public.depot'::regclass), 'gone')`
	var state string
	err := d.pool.QueryRow(d.ctx, q).Scan(&state)
	if err != nil || state != (map[string]string{"pending": "true", "detached": "gone"})[phase] {
		t.Fatalf("PG%d %s depot state %q %T", d.major, phase, state, err)
	}
	r := partitionDB{PG: d.major, Phase: phase, Members: partitionMembers(t, d),
		Expected: map[string]string{"public.depot": "U"}, Observed: map[string]string{}}
	if ops := r.probe(t, d, partitionLeaves()[2], "depot"); ops != "" {
		r.Observed["public.depot"] = ops
	}
	pubLog(t, "PARTITIONDB", r)
	if !maps.Equal(r.Expected, r.Observed) ||
		!slices.Equal(r.Members, []string{"parcels/RU/c*", "parcels/RU/tree"}) {
		t.Errorf("PG%d %s unexpected depot writes or membership", d.major, phase)
	}
	for _, m := range []string{PGUpgrade, Logical, BlueGreen} {
		partitionPhase{name: phase}.inspect(t, d, m, r.Observed)
	}
	(*count)++
}

// Hold the reader until phase one has committed. Release and join even on a failed assertion.
func partitionDetach(t *testing.T, d liveDB, count *int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(d.ctx, 10*time.Second)
	defer cancel()
	d.ctx = ctx
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("PG%d begin reader %T", d.major, err)
	}
	var done chan error
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		if err := tx.Rollback(cleanup); err != nil {
			t.Errorf("PG%d release reader %T", d.major, err)
		}
		if done != nil {
			if err := <-done; err != nil {
				t.Errorf("PG%d finish detach %T %s", d.major, err, sqlState(err))
			}
		}
	}()
	if _, err = tx.Exec(ctx, "SELECT 1 FROM ONLY public.parcel_tree"); err != nil {
		t.Fatalf("PG%d hold parent %T", d.major, err)
	}
	done = make(chan error, 1)
	go func() {
		const q = "ALTER TABLE public.parcel_tree DETACH PARTITION public.depot CONCURRENTLY"
		_, err := d.pool.Exec(ctx, q)
		done <- err
	}()
	const pending = `SELECT inhdetachpending FROM pg_catalog.pg_inherits
  WHERE inhrelid='public.depot'::regclass AND inhparent='public.parcel_tree'::regclass`
	for ready := false; !ready; {
		if err = tx.QueryRow(ctx, pending).Scan(&ready); err != nil {
			t.Fatalf("PG%d wait for pending detach %T %s", d.major, err, sqlState(err))
		}
		if !ready {
			time.Sleep(10 * time.Millisecond)
		}
	}
	partitionDepot(t, d, "pending", count)
}

// Serial stages share one disposable database. Only DETACH uses concurrent sessions.
func TestPG19PublicationPartition(t *testing.T) {
	d := newDB(t, "")
	const q = `SELECT current_database()=$1 AND NOT pg_is_in_recovery()
  AND NOT EXISTS (SELECT FROM pg_catalog.pg_publication)`
	var ready bool
	err := d.pool.QueryRow(d.ctx, q, d.name).Scan(&ready)
	if err != nil || !ready || d.major < 14 || d.major > 19 {
		t.Fatalf("expected an empty disposable PG14-19 primary, got PG%d %T", d.major, err)
	}
	count := 0
	defer partitionFinish(t, d, &count)
	partitionSetup(t, d)
	for _, p := range partitionPhases(d.major) {
		observed := p.observe(t, d)
		for _, method := range []string{PGUpgrade, Logical, BlueGreen} {
			p.inspect(t, d, method, observed)
		}
		count++
	}
	if d.major >= 15 {
		partitionDetach(t, d, &count)
		partitionDepot(t, d, "detached", &count)
	}
}
