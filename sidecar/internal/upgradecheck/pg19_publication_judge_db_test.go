package upgradecheck

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Serial by design. Each stage changes the same publication and reads its saved history.
// No subscriber, server configuration or keys. Both tables keep FULL throughout.
func TestPG19PublicationJudge(t *testing.T) {
	d := newDB(t, "")
	if d.major < 14 || d.major > 19 {
		t.Fatalf("expected PG14-19, got PG%d", d.major)
	}
	d.exec(t, "CREATE SCHEMA sage", `CREATE TABLE sage.upgrade_briefs (
  id bigserial, database text NOT NULL, target_major int NOT NULL,
  built_at timestamptz NOT NULL DEFAULT now(), brief jsonb NOT NULL, hash text NOT NULL)`,
		"ALTER TABLE sage.upgrade_briefs REPLICA IDENTITY FULL",
		"CREATE TABLE public.parcels (batch integer, amount integer)",
		"ALTER TABLE public.parcels REPLICA IDENTITY FULL",
		`CREATE PUBLICATION parcel_changes FOR TABLE public.parcels WITH (publish='insert')`)
	const narrow = "ALTER PUBLICATION parcel_changes SET TABLE public.parcels (amount)"
	if d.major >= 15 {
		d.exec(t, narrow)
	}
	var history []judgePublicationRow
	phase := func(name string) {
		risk := judgePublicationWrites(t, d, name)
		judgePublicationPlan(t, d, name, risk, &history)
	}
	phase("insert only")
	d.exec(t, `ALTER PUBLICATION parcel_changes SET (publish='update')`)
	phase("UPDATE")
	if d.major >= 15 {
		d.exec(t, "ALTER PUBLICATION parcel_changes SET TABLE public.parcels (batch, amount)")
		phase("explicit all")
		d.exec(t, narrow)
	}
	d.exec(t, `ALTER PUBLICATION parcel_changes SET (publish='delete')`)
	phase("DELETE")
	d.exec(t, "ALTER PUBLICATION parcel_changes SET TABLE public.parcels",
		`ALTER PUBLICATION parcel_changes SET (publish='update, delete')`)
	if d.major >= 15 {
		// Delete the retained row after removing the list.
		judgePublicationWrite(t, d, judgeParcelRemove, "", nil, nil)
	}
	phase("restored")
	judgePublicationHistory(t, d, history)
}

const judgeParcelRemove = "DELETE FROM public.parcels WHERE batch = 1"

func judgePublicationWrites(t *testing.T, d liveDB, phase string) string {
	t.Helper()
	const insert = "INSERT INTO public.parcels VALUES (1, 10)"
	const update = "UPDATE public.parcels SET amount = 20 WHERE batch = 1"
	start, end := []int32{10}, []int32{20}
	judgePublicationWrite(t, d, insert, "", start, nil)
	risk := ""
	if judgePublicationWrite(t, d, update, "UPDATE", end, start) {
		risk, end = "UPDATE", start
	}
	if judgePublicationWrite(t, d, judgeParcelRemove, "DELETE", nil, end) {
		if risk != "" {
			t.Fatalf("PG%d %s rejected both writes", d.major, phase)
		}
		risk = "DELETE"
	}
	expected := ""
	if d.major >= 15 && (phase == "UPDATE" || phase == "DELETE") {
		expected = phase
	}
	// Observe whether an explicit full list behaves like no list on this major.
	validExtra := phase == "explicit all" && risk == "UPDATE"
	if risk != expected && !validExtra {
		t.Fatalf("PG%d %s rejected %q, want %q", d.major, phase, risk, expected)
	}
	t.Logf("PG%d %s rejected=%q, checked every resulting row", d.major, phase, risk)
	return risk
}

func judgePublicationWrite(t *testing.T, d liveDB, sql, op string, ok, rejected []int32) bool {
	t.Helper()
	tag, err := d.pool.Exec(d.ctx, sql)
	want := ok
	if err != nil {
		var pg *pgconn.PgError
		if op == "" || !errors.As(err, &pg) || tag.RowsAffected() != 0 {
			t.Fatalf("PG%d unexpected result from %s, %d rows, %T", d.major, sql,
				tag.RowsAffected(), err)
		}
		detail := strings.ToLower(pg.Message + " " + pg.Detail)
		if len(pg.Code) != 5 || !strings.Contains(detail, "column list") ||
			!strings.Contains(detail, "replica identity") {
			t.Fatalf("PG%d unexpected %s rejection, SQLSTATE %s", d.major, op, pg.Code)
		}
		want = rejected
		t.Logf("PG%d publisher rejected %s for FULL column list, SQLSTATE %s",
			d.major, op, pg.Code)
	} else if tag.RowsAffected() != 1 {
		t.Fatalf("PG%d expected one row from %s, got %d", d.major, sql, tag.RowsAffected())
	}
	var amounts []int32
	const read = "SELECT ARRAY(SELECT amount FROM public.parcels ORDER BY batch)"
	if readErr := d.pool.QueryRow(d.ctx, read).Scan(&amounts); readErr != nil ||
		!slices.Equal(amounts, want) {
		t.Fatalf("PG%d after %s got %v, %T, want %v", d.major, sql, amounts, readErr, want)
	}
	return err != nil
}

type judgePublicationRow struct {
	id     int64
	method string
	hash   string
	u1     Check
	risk   string
}

func judgePublicationPlan(t *testing.T, d liveDB, phase, risk string,
	rows *[]judgePublicationRow) {
	t.Helper()
	for _, method := range []string{PGUpgrade, Logical, BlueGreen} {
		target := Target{Major: 19, Method: method, Provider: "self-managed"}
		r, er := Run(d.ctx, d.pool, target, Options{})
		b, eb := BuildBrief(d.ctx, d.pool, target, BriefOptions{})
		if d.major == 19 {
			if !errors.Is(er, ErrInvalidTarget) || !errors.Is(eb, ErrInvalidTarget) ||
				!reflect.DeepEqual(r, Report{}) || !reflect.DeepEqual(b, Brief{}) {
				t.Fatalf("PG19 %s %s same-major refusal missing", phase, method)
			}
			u := judgePublicationCurrent(t, d, method)
			judgePublicationVerdict(t, d.major, phase, method, risk, u)
			continue
		}
		if er != nil || eb != nil || r.SourceMajor != d.major || r.Database != d.name ||
			r.Target != target || b.Source.Major != d.major || b.Target.Major != 19 ||
			b.Method != method || b.Database != d.name || b.Provider != target.Provider {
			t.Fatalf("PG%d %s %s unexpected plan, %T / %T", d.major, phase, method, er, eb)
		}
		u := mustCheck(t, r, "U1")
		judgePublicationVerdict(t, d.major, phase, method, risk, u)
		judgePublicationFinding(t, r, u, risk)
		blocked := hasCheckBlocker(b, "U1")
		if !reflect.DeepEqual(b.ReplicaIdentity, &u) || blocked != (u.Status == Block) ||
			slices.Contains(b.Blockers.Unknown, "U1") {
			t.Errorf("PG%d %s %s lost U1 in brief or blocker list", d.major, phase, method)
		}
		judgePublicationStore(t, d, b, risk, u, rows)
	}
}

// PG19 cannot upgrade to itself. Exercise U1 in isolation against its real catalogs.
func judgePublicationCurrent(t *testing.T, d liveDB, method string) Check {
	t.Helper()
	var u Check
	opts := pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}
	err := pgx.BeginTxFunc(d.ctx, d.pool, opts, func(tx pgx.Tx) error {
		src, err := readSource(d.ctx, tx)
		if err != nil {
			return err
		}
		u, err = checkIdentity(d.ctx, tx, input{src: src, target: Target{Method: method}})
		return err
	})
	if err != nil {
		t.Fatalf("PG19 %s direct U1 read failed, %T", method, err)
	}
	return u
}

func judgePublicationVerdict(t *testing.T, major int, phase, method, risk string, u Check) {
	t.Helper()
	t.Logf("PG%d %s %s U1=%s total=%d", major, phase, method, u.Status, u.Total)
	if risk == "" {
		if u.Status != Pass || u.Total != 0 || len(u.Rows) != 0 || u.Incomplete {
			t.Errorf("PG%d %s %s expected a clean FULL table", major, phase, method)
		}
		return
	}
	want := Block
	if method == PGUpgrade {
		want = Warn
	}
	if u.Status != want || u.Incomplete || u.Total != 1 || len(u.Rows) != 1 {
		t.Errorf("PG%d %s %s rejected %s, U1=%s (%d), want %s (1)",
			major, phase, method, risk, u.Status, u.Total, want)
		return
	}
	row := u.Rows[0]
	if row["table"] != "public.parcels" || row["replica_identity"] != "full" {
		t.Errorf("PG%d %s %s lost table or FULL mode", major, phase, method)
	}
	evidence := strings.ToLower(u.Reason)
	for _, value := range row {
		evidence += " " + strings.ToLower(value)
	}
	for _, word := range []string{"column", "publisher", strings.ToLower(risk)} {
		if !strings.Contains(evidence, word) {
			t.Errorf("PG%d %s %s U1 missing %q", major, phase, method, word)
		}
	}
}

func judgePublicationFinding(t *testing.T, r Report, u Check, risk string) {
	t.Helper()
	seen, want := 0, 0
	if risk != "" {
		want = 1
	}
	method, severity := r.Target.Method, "warning"
	if method == PGUpgrade {
		severity = "info"
	}
	for _, f := range Findings(r) {
		if f.Detail["check"] != "U1" {
			continue
		}
		seen++
		doc, err := json.Marshal(f.Detail["rows"])
		var got []Row
		if err != nil || json.Unmarshal(doc, &got) != nil || !reflect.DeepEqual(got, u.Rows) ||
			f.Severity != severity || f.Category != Category || f.Detail["method"] != method ||
			f.Detail["reason"] != u.Reason || f.Detail["status"] != string(u.Status) ||
			f.Detail["total"] != u.Total || f.Recommendation != u.Reason ||
			f.RecommendedSQL != "" || f.RollbackSQL != "" {
			t.Errorf("PG%d %s %s U1 finding lost evidence", r.SourceMajor, method, risk)
		}
	}
	if seen != want {
		t.Errorf("PG%d %s %s got %d U1 findings, want %d", r.SourceMajor, method, risk, seen, want)
	}
}

func judgePublicationStore(t *testing.T, d liveDB, b Brief, risk string, u Check,
	rows *[]judgePublicationRow) {
	t.Helper()
	stored, err := StoreBrief(d.ctx, d.pool, b)
	if err != nil || !stored.Stored || stored.ID < 1 || stored.Hash != b.Hash {
		t.Fatalf("PG%d %s expected distinct method history, %T", d.major, b.Method, err)
	}
	again, err := StoreBrief(d.ctx, d.pool, b)
	if err != nil || again.Stored || again.ID != stored.ID || again.Hash != b.Hash {
		t.Fatalf("PG%d %s replay changed saved row, %T", d.major, b.Method, err)
	}
	for _, prev := range *rows {
		if prev.method == b.Method && prev.risk != risk &&
			(prev.hash == b.Hash || reflect.DeepEqual(prev.u1, u)) {
			t.Errorf("PG%d %s U1 history missed publisher change %q to %q",
				d.major, b.Method, prev.risk, risk)
			break
		}
	}
	*rows = append(*rows, judgePublicationRow{stored.ID, b.Method, b.Hash, u, risk})
}

func judgePublicationHistory(t *testing.T, d liveDB, rows []judgePublicationRow) {
	t.Helper()
	want := 15
	if d.major == 14 {
		want = 12
	} else if d.major == 19 {
		want = 0
	}
	if n := briefRows(t, d); n != want || len(rows) != want {
		t.Fatalf("PG%d saved %d rows, tracked %d, want %d", d.major, n, len(rows), want)
	}
	const q = `SELECT brief, hash FROM sage.upgrade_briefs
WHERE id = $1 AND database = $2 AND target_major = 19`
	for _, row := range rows {
		var b Brief
		var hash string
		err := d.pool.QueryRow(d.ctx, q, row.id, d.name).Scan(&b, &hash)
		if err != nil || hash != row.hash || b.Hash != hash || b.Method != row.method ||
			b.Database != d.name || b.Source.Major != d.major || b.Target.Major != 19 ||
			!reflect.DeepEqual(b.ReplicaIdentity, &row.u1) {
			t.Errorf("PG%d %s historical U1 changed for row %d, %T",
				d.major, row.method, row.id, err)
		}
	}
	t.Logf("PG%d checked %d stored U1 rows after recovery", d.major, want)
}
