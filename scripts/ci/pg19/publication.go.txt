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

	"github.com/jackc/pgx/v5/pgconn"
)

const (
	pubOpen = `"Sales Lab"."Open Orders"`
	pubPaid = `"Sales Lab"."Paid Orders"`
	pubFeed = `"Sales Lab".arrivals`
)

type pubWrite struct {
	Op, Code string
	Affected int64
	After    []int32
}

type pubTruth struct {
	PG                           int
	WAL                          string
	Created, InsertOnly, Dropped bool
	Writes                       []pubWrite
}

func pubLog(t *testing.T, tag string, data any) {
	t.Helper()
	line, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("encode %s: %T", tag, err)
	}
	t.Logf("%s %s", tag, line)
}

func pubDDL(t *testing.T, d liveDB, step string, statements ...string) {
	t.Helper()
	for i, q := range statements {
		if _, err := d.pool.Exec(d.ctx, q); err != nil {
			t.Fatalf("PG%d %s statement %d: %T %s", d.major, step, i+1, err, sqlState(err))
		}
	}
}

func (p *pubTruth) finish(t *testing.T, d liveDB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	const drop = "DROP PUBLICATION IF EXISTS order_changes, arrivals_only"
	_, err := d.pool.Exec(ctx, drop)
	var n int
	read := d.pool.QueryRow(ctx, "SELECT count(*) FROM pg_publication").Scan(&n)
	p.Dropped = err == nil && read == nil && n == 0
	pubLog(t, "PUBLICATIONDB", p)
	if !p.Dropped {
		t.Errorf("PG%d publication cleanup: drop %T read %T remaining %d", d.major, err, read, n)
	}
}

// Require the intended publication flags and the table's current identity on the publisher.
func pubMember(t *testing.T, d liveDB, pub, table, identity string, all bool) {
	t.Helper()
	const q = `SELECT p.pubinsert, p.pubupdate, p.pubdelete, p.pubtruncate, c.relreplident::text
  FROM pg_catalog.pg_publication p JOIN pg_catalog.pg_publication_rel m ON m.prpubid=p.oid
  JOIN pg_catalog.pg_class c ON c.oid=m.prrelid
  WHERE p.pubname=$1 AND c.oid=$2::regclass AND NOT p.puballtables`
	var insert, update, del, trunc bool
	var mode string
	err := d.pool.QueryRow(d.ctx, q, pub, table).Scan(&insert, &update, &del, &trunc, &mode)
	if err != nil || !insert || update != all || del != all || trunc != all || mode != identity {
		t.Fatalf("PG%d %s publication membership or flags: %T", d.major, pub, err)
	}
}

// Every command commits or fails independently. Read the complete row set after each one.
func (p *pubTruth) write(t *testing.T, d liveDB, op, q, read, code string, want ...int32) {
	t.Helper()
	tag, err := d.pool.Exec(d.ctx, q)
	w := pubWrite{Op: op, Code: "ok", Affected: tag.RowsAffected()}
	if err != nil {
		var pg *pgconn.PgError
		if !errors.As(err, &pg) {
			t.Fatalf("PG%d %s: %T", d.major, op, err)
		}
		w.Code = pg.Code
	}
	readErr := d.pool.QueryRow(d.ctx, read).Scan(&w.After)
	p.Writes = append(p.Writes, w)
	n := int64(1)
	if code != "ok" {
		n = 0
	}
	if readErr != nil || w.Code != code || w.Affected != n || !slices.Equal(w.After, want) {
		t.Fatalf("PG%d %s expected %s / %d / %v, read %T", d.major, op, code, n, want, readErr)
	}
}

func (p *pubTruth) setup(t *testing.T, d liveDB) {
	t.Helper()
	pubDDL(t, d, "setup", "CREATE SCHEMA sage", `CREATE TABLE sage.upgrade_briefs (
  id bigserial, database text NOT NULL, target_major int NOT NULL,
  built_at timestamptz NOT NULL DEFAULT now(), brief jsonb NOT NULL, hash text NOT NULL)`,
		"ALTER TABLE sage.upgrade_briefs REPLICA IDENTITY FULL",
		`CREATE SCHEMA "Sales Lab"`,
		`CREATE TABLE "Sales Lab"."Open Orders" (n integer NOT NULL)`,
		`CREATE PUBLICATION order_changes FOR TABLE "Sales Lab"."Open Orders"`)
	pubMember(t, d, "order_changes", pubOpen, "d", true)
	p.Created = true
	const read = `SELECT ARRAY(SELECT n FROM "Sales Lab"."Open Orders" ORDER BY n)`
	p.write(t, d, "insert", `INSERT INTO "Sales Lab"."Open Orders" VALUES (41)`, read, "ok", 41)
	p.write(t, d, "update", `UPDATE "Sales Lab"."Open Orders" SET n=42 WHERE n=41`,
		read, "55000", 41)
	p.write(t, d, "delete", `DELETE FROM "Sales Lab"."Open Orders" WHERE n=41`,
		read, "55000", 41)
}

func (p *pubTruth) limited(t *testing.T, d liveDB) {
	t.Helper()
	pubDDL(t, d, "limited", `CREATE TABLE "Sales Lab".arrivals (n integer NOT NULL)`,
		`ALTER TABLE "Sales Lab".arrivals REPLICA IDENTITY NOTHING`,
		`CREATE PUBLICATION arrivals_only FOR TABLE "Sales Lab".arrivals WITH (publish='insert')`)
	pubMember(t, d, "arrivals_only", pubFeed, "n", false)
	p.InsertOnly = true
	const read = `SELECT ARRAY(SELECT n FROM "Sales Lab".arrivals ORDER BY n)`
	p.write(t, d, "limited-insert", `INSERT INTO "Sales Lab".arrivals VALUES (11)`, read, "ok", 11)
	p.write(t, d, "limited-update", `UPDATE "Sales Lab".arrivals SET n=12 WHERE n=11`,
		read, "ok", 12)
	p.write(t, d, "limited-delete", `DELETE FROM "Sales Lab".arrivals WHERE n=12`, read, "ok")
}

func (p *pubTruth) recover(t *testing.T, d liveDB) {
	t.Helper()
	pubDDL(t, d, "full", `ALTER TABLE "Sales Lab"."Paid Orders" REPLICA IDENTITY FULL`,
		`ALTER TABLE "Sales Lab".arrivals REPLICA IDENTITY FULL`)
	pubMember(t, d, "order_changes", pubPaid, "f", true)
	pubMember(t, d, "arrivals_only", pubFeed, "f", false)
	const read = `SELECT ARRAY(SELECT n FROM "Sales Lab"."Paid Orders" ORDER BY n)`
	p.write(t, d, "full-update", `UPDATE "Sales Lab"."Paid Orders" SET n=42 WHERE n=41`,
		read, "ok", 42)
	p.write(t, d, "full-delete", `DELETE FROM "Sales Lab"."Paid Orders" WHERE n=42`, read, "ok")
}

type pubReceipt struct {
	PG, Total                  int
	Method, Phase, Reason      string
	Want, Got                  Status
	Rows                       []Row
	ID                         int64
	Hash                       string
	Wire, Bound, Saved, Repeat bool
	Original, Refused          bool
	Errors                     []string
}

func (j *pubReceipt) check(ok bool, label string) {
	if !ok {
		j.Errors = append(j.Errors, label)
	}
}

func (j *pubReceipt) finish(t *testing.T) {
	pubLog(t, "PUBLICATION", j)
	if len(j.Errors) > 0 {
		t.Fail()
	}
}

func (j *pubReceipt) advice() {
	s := strings.ToLower(j.Reason)
	has := func(pattern string) bool { return regexp.MustCompile(pattern).MatchString(s) }
	if j.Total == 1 {
		j.check(has(`\b1 table\b`) && !has(`\b1 table (have|lack|are)\b`), "singular")
	} else {
		j.check(has(`\b2 tables\b`) && !has(`\b2 tables (has|lacks|is)\b`), "plural")
	}
	j.check(has("replica identity") && has("publish") && has("update") && has("delete") &&
		has("fail|reject|error|refus|block"), "publisher risk")
	j.check(has("insert") && has("can|may|still|succeed|possible|allow"), "insert control")
	j.check(!has(`(stop|fail|block)\w* (at|in|during) (its |the )?pre[- ]?checks?`) &&
		!has("would stop at them"), "unconditional precheck")
	j.check(has("full|primary key") && has("verify|test|rehears|check|confirm|validat") &&
		has("copy|clone|rehears"), "verified remedy")
	if j.Method == PGUpgrade {
		j.check(has("pg_upgrade") && has("cop(y|ies)|carr(y|ies)|in.place|physical|proceed"),
			"physical distinction")
	}
}

func (j *pubReceipt) report(r Report, want map[string]string) Check {
	u, ok := r.Check("U1")
	j.Got, j.Total, j.Rows = u.Status, u.Total, u.Rows
	if u.SQLState == "" && !u.Incomplete && u.Status != Unknown {
		j.Reason = u.Reason
	}
	j.check(ok && u.ID == "U1" && j.Got == j.Want && j.Total == len(want) &&
		len(u.Rows) == len(want) && len(u.Skipped) == 0 && j.Reason != "", "verdict")
	got := map[string]string{}
	for _, row := range u.Rows {
		got[row["table"]] = row["replica_identity"]
	}
	j.check(reflect.DeepEqual(got, want), "qualified evidence")
	sev, n := "info", 0
	if j.Want == Block {
		sev = "warning"
	}
	if j.Want != Pass {
		j.advice()
	}
	for _, f := range Findings(r) {
		if f.Detail["check"] != "U1" {
			continue
		}
		n++
		rows, er := json.Marshal(u.Rows)
		actual, ea := json.Marshal(f.Detail["rows"])
		j.check(er == nil && ea == nil && string(rows) == string(actual) &&
			f.Severity == sev && f.Recommendation == u.Reason &&
			f.Detail["status"] == string(j.Want) && f.Detail["total"] == len(want),
			"finding evidence")
	}
	j.check(n == 0 && j.Want == Pass || n == 1 && j.Want != Pass, "finding count")
	return u
}

func pubJSON(t *testing.T, from, out any) {
	t.Helper()
	doc, err := json.Marshal(from)
	if err == nil {
		err = json.Unmarshal(doc, out)
	}
	if err != nil {
		t.Fatalf("round-trip publication evidence: %T", err)
	}
}

// Compare via the wire so the challenge also compiles before Brief gains the optional check.
// Vary status and name separately while holding all other sections and text constant.
func (j *pubReceipt) projection(t *testing.T, b Brief, u Check) {
	t.Helper()
	var doc map[string]json.RawMessage
	pubJSON(t, b, &doc)
	var got Check
	j.Wire = json.Unmarshal(doc["replica_identity"], &got) == nil && reflect.DeepEqual(got, u)
	j.check(j.Wire, "brief projection")
	delete(doc, "replica_identity")
	var legacy Brief
	var old map[string]json.RawMessage
	pubJSON(t, doc, &legacy)
	pubJSON(t, legacy, &old)
	_, added := old["replica_identity"]
	j.check(!added, "legacy omission")
	if !j.Wire {
		return
	}
	diff := func() bool {
		var edited Brief
		var value json.RawMessage
		pubJSON(t, got, &value)
		doc["replica_identity"] = value
		pubJSON(t, doc, &edited)
		return briefHash(edited) != b.Hash
	}
	j.Bound = !diff()
	got.Status = Unknown
	j.Bound = j.Bound && diff()
	if len(got.Rows) > 0 {
		got.Status = u.Status
		got.Rows[0]["table"] = `"Sales Lab".different`
		j.Bound = j.Bound && diff()
	}
	j.check(j.Bound, "hash binding")
}

type pubRecord struct {
	id           int64
	hash, method string
	u            Check
}

func (p pubRecord) exists(t *testing.T, d liveDB) bool {
	t.Helper()
	const q = `SELECT hash, brief FROM sage.upgrade_briefs
  WHERE id=$1 AND database=$2 AND target_major=19`
	var hash string
	var saved struct {
		Hash     string `json:"hash"`
		Method   string `json:"method"`
		Identity *Check `json:"replica_identity"`
	}
	err := d.pool.QueryRow(d.ctx, q, p.id, d.name).Scan(&hash, &saved)
	if err != nil {
		t.Fatalf("PG%d read history row %d: %T", d.major, p.id, err)
	}
	return hash == p.hash && saved.Hash == p.hash && saved.Method == p.method &&
		reflect.DeepEqual(saved.Identity, &p.u)
}

func (j *pubReceipt) record(t *testing.T, d liveDB, b Brief, u Check, old map[string]pubRecord) {
	t.Helper()
	first, err := StoreBrief(d.ctx, d.pool, b)
	if err != nil {
		t.Fatalf("PG%d %s store: %T", d.major, j.Phase, err)
	}
	second, err := StoreBrief(d.ctx, d.pool, b)
	if err != nil {
		t.Fatalf("PG%d %s repeat: %T", d.major, j.Phase, err)
	}
	j.ID = first.ID
	j.Hash = b.Hash[:min(16, len(b.Hash))]
	j.Repeat = !second.Stored && second.ID == first.ID && second.Hash == b.Hash
	j.check(j.Repeat, "repeat")
	now := pubRecord{j.ID, b.Hash, j.Method, u}
	j.Saved = first.Stored && first.ID > 0 && first.Hash == b.Hash && now.exists(t, d)
	j.check(j.Saved, "saved evidence")
	if j.Phase == "single" {
		old[j.Method] = now
		return
	}
	before := old[j.Method]
	j.check(j.ID > before.id && b.Hash != before.hash, "history delta")
	j.Original = before.exists(t, d)
	j.check(j.Original, "original evidence")
	if j.Phase == "renamed" {
		j.check(u.Total == before.u.Total && u.Status == before.u.Status, "stable count")
	}
}

func (j *pubReceipt) run(t *testing.T, d liveDB, want map[string]string, old map[string]pubRecord) {
	t.Helper()
	defer j.finish(t)
	target := Target{Major: 19, Method: j.Method, Provider: "self-managed"}
	opts := Options{Now: func() time.Time { return time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC) }}
	r, er := Run(d.ctx, d.pool, target, opts)
	b, eb := BuildBrief(d.ctx, d.pool, target, BriefOptions{Options: opts})
	if d.major == 19 {
		j.Refused = target.ValidateStatic() == nil && errors.Is(er, ErrInvalidTarget) &&
			errors.Is(eb, ErrInvalidTarget) && reflect.DeepEqual(r, Report{}) &&
			reflect.DeepEqual(b, Brief{})
		j.check(j.Refused, "same-major refusal")
		return
	}
	if er != nil || eb != nil {
		t.Fatalf("PG%d %s %s: report %T brief %T", d.major, j.Method, j.Phase, er, eb)
	}
	j.check(r.Database == d.name && r.SourceMajor == d.major && r.Target == target &&
		b.Database == d.name && b.Source.Major == d.major && b.Target.Major == 19 &&
		b.Method == j.Method && b.Provider == target.Provider && b.BuiltAt.Equal(opts.Now()) &&
		len(b.Hash) == 64 && b.Hash == briefHash(b), "plan identity")
	j.Want = Block
	if len(want) == 0 {
		j.Want = Pass
	} else if j.Method == PGUpgrade {
		j.Want = Warn
	}
	u := j.report(r, want)
	j.projection(t, b, u)
	n := 0
	for _, item := range b.Blockers.Items {
		if item.Check == "U1" {
			n++
			j.check(item.Total == len(want) && item.Reason == u.Reason, "blocker evidence")
		}
	}
	j.check(!slices.Contains(b.Blockers.Unknown, "U1") &&
		(n == 1 && j.Want == Block || n == 0 && j.Want != Block), "blocker count")
	j.record(t, d, b, u, old)
}

// Serial by design. Each action changes the same publication or the same saved history.
// No receiver, slot, decoding or delivery. PG19 exercises every SQL control on its own primary.
func TestPG19PublicationReadiness(t *testing.T) {
	d := newDB(t, "")
	p := pubTruth{PG: d.major}
	var ready bool
	const q = `SELECT current_setting('wal_level'), NOT pg_is_in_recovery()
  AND current_database()=$1 AND NOT EXISTS (SELECT FROM pg_catalog.pg_publication)`
	err := d.pool.QueryRow(d.ctx, q, d.name).Scan(&p.WAL, &ready)
	if err != nil || !ready || d.major < 14 || d.major > 19 {
		t.Fatalf("expected empty disposable primary PG14-19, got PG%d: %T", d.major, err)
	}
	defer p.finish(t, d)
	old := make(map[string]pubRecord)
	plan := func(phase string, want map[string]string) {
		if d.major == 19 {
			if phase != "single" {
				return
			}
			phase = "refusal"
		}
		for _, method := range []string{PGUpgrade, Logical, BlueGreen} {
			j := pubReceipt{PG: d.major, Method: method, Phase: phase, Errors: []string{}}
			j.run(t, d, want, old)
		}
	}
	p.setup(t, d)
	plan("single", map[string]string{pubOpen: "default"})
	pubDDL(t, d, "rename", `ALTER TABLE "Sales Lab"."Open Orders" RENAME TO "Paid Orders"`)
	pubMember(t, d, "order_changes", pubPaid, "d", true)
	plan("renamed", map[string]string{pubPaid: "default"})
	p.limited(t, d)
	plan("mixed", map[string]string{pubPaid: "default", pubFeed: "nothing"})
	p.recover(t, d)
	plan("full", map[string]string{})
}
