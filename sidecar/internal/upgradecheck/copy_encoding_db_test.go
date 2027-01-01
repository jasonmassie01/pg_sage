package upgradecheck

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// PostgreSQL 19 removed MULE_INTERNAL. SQL_ASCII exercises the raw byte
// boundary on every runner. Real MULE catalogs run on each supported source.
func TestCopyEncodingCatalog(t *testing.T) {
	const locale = " LC_COLLATE 'C' LC_CTYPE 'C'"
	raw := newDB(t, "ENCODING 'SQL_ASCII'"+locale)
	t.Run("SQL_ASCII", func(t *testing.T) { checkRawCatalog(t, raw) })
	if raw.major <= 18 {
		t.Run("MULE_INTERNAL", func(t *testing.T) {
			// Shared statement texts outlive DROP DATABASE. UTF8 readers cannot
			// convert even the first version query recorded from a MULE session.
			opts := "ENCODING 'MULE_INTERNAL'" + locale
			d := newDBWithParams(t, raw.cfg.ConnString(), opts,
				map[string]string{"pg_stat_statements.track": "none"})
			checkRawCatalog(t, d)
			checkMuleRoutine(t, d)
		})
	}
	t.Run("LATIN1", func(t *testing.T) {
		d := newDB(t, "ENCODING 'LATIN1'"+locale)
		tx, _ := currentCatalog(t, d)
		if _, err := tx.Exec(d.ctx, Tag+"SET LOCAL client_encoding = 'UTF8'"); err != nil {
			t.Fatal(err)
		}
		const query = Tag + "SELECT pg_catalog.chr(233), 1::bigint LIMIT $1"
		rows, n, err := readPart(d.ctx, tx, []string{"name"}, query)
		if err != nil || n != 1 || len(rows) != 1 || rows[0]["name"] != "é" {
			t.Fatalf("lost a converted LATIN1 character: %+v (%v)", rows, err)
		}
		members, err := readCopyMembers(d.ctx, encodingRows{Tx: tx, name: "café"}, d.major)
		if err != nil || len(members) != 2 || members[1].Name != "café" {
			t.Fatalf("converted membership mismatch: %+v (%v)", members, err)
		}
	})
}

// C3 A9 also happens to be valid UTF8. Neither it nor a Latin-1 MULE
// character (81 E9) can be consumed as Unicode on a raw connection.
func checkRawCatalog(t *testing.T, d liveDB) {
	t.Helper()
	tx, in := currentCatalog(t, d)
	const query = Tag + `SELECT CASE WHEN i=$2::int THEN $3::text ELSE '' END, count(*) OVER ()
 FROM pg_catalog.generate_series(1,$2::int) i ORDER BY i LIMIT $1`
	for _, n := range []int{1, MaxRows} {
		for _, name := range []string{"raw_\xc3\xa9", "raw_\x81\xe9"} {
			rows, count, err := readPart(d.ctx, tx, []string{"name"}, query, n, name)
			if err == nil || count != 0 || len(rows) != 0 || strings.Contains(err.Error(), "raw_") {
				t.Errorf("unreadable row %d accepted or exposed: %d rows, %v", n, len(rows), err)
			}
		}
	}
	for _, name := range []string{"", "ASCII_\x7f", "quoted\n\"value"} {
		rows, count, err := readPart(d.ctx, tx, []string{"name"}, query, 1, name)
		if err != nil || count != 1 || len(rows) != 1 || rows[0]["name"] != name {
			t.Errorf("a recoverable gap affected later ASCII evidence %q: %+v %v", name, rows, err)
		}
	}
	q := encodingRows{Tx: tx, name: "raw_\xc3\xa9"}
	t.Run("inventory", func(t *testing.T) { checkEncodingMembers(t, q, d.major) })
	t.Run("U5", func(t *testing.T) { checkEncodingText(t, q, in.src) })
	t.Run("startup", func(t *testing.T) { checkEncodingFiles(t, q) })
}

func requireMuleIsolation(t *testing.T, ctx context.Context, tx pgx.Tx) {
	t.Helper()
	const sql = Tag + `SELECT current_setting('server_encoding'),
		current_setting('pg_stat_statements.track')`
	var encoding, tracking string
	if err := tx.QueryRow(ctx, sql).Scan(&encoding, &tracking); err != nil {
		t.Fatalf("check MULE session isolation: %v", err)
	}
	if encoding != "MULE_INTERNAL" || tracking != "none" {
		t.Fatalf("encoding/tracking = %q/%q, want MULE_INTERNAL/none", encoding, tracking)
	}
}

// These are constant fixture statements in a disposable database. The first
// snapshot remains open while a second connection adds an unreadable name.
func checkMuleRoutine(t *testing.T, d liveDB) {
	t.Helper()
	d.exec(t, Tag+toBytes, Tag+`CREATE FUNCTION public."Order Case"(integer)
		RETURNS int LANGUAGE sql SET standard_conforming_strings = off AS 'SELECT 42'`)
	before, _ := currentCatalog(t, d)
	requireMuleIsolation(t, d.ctx, before)
	got, err := ReadCopyChecks(d.ctx, before, d.major)
	requireCopyEvidence(t, got, err, [4]int{0, 1, 1, 0})
	requireCopySetting(t, got[1], "routine", `public."Order Case"(integer)`, stringMode)

	const raw = "CREATE FUNCTION public.\"legacy_\xc3\xa9\"() RETURNS int LANGUAGE sql " +
		"SET standard_conforming_strings = off AS 'SELECT 42'"
	d.exec(t, Tag+raw)
	after, _ := currentCatalog(t, d)
	requireMuleIsolation(t, d.ctx, after)
	got, err = ReadCopyChecks(d.ctx, after, d.major)
	if err != nil || len(got) != 4 || got[0].Status != Pass || got[3].Status != Pass ||
		got[1].Status != Unknown || !got[1].Incomplete || got[1].Reason == "" ||
		got[1].Total != 0 || len(got[1].Rows) != 0 || got[2].Status != Block ||
		got[2].Total != 1 || len(got[2].Rows) != 1 || got[2].Rows[0]["object"] != "uuid to bytea" {
		t.Fatalf("expected a routine gap with independent cast evidence: %+v (%v)", got, err)
	}
	r := planSample(t, func(n int, s *copySnapshot) error {
		if n == 1 {
			s.Shared[0] = encodingBlocker()
		}
		if n == 3 {
			s.Checks = got
		}
		return nil
	})
	requireEncodingBlocker(t, r)
	wire, err := json.Marshal(r)
	if err != nil || r.Local.Blockers != 1 || r.Local.Complete ||
		!strings.Contains(r.Local.Databases[1].Gap, "routine_settings") ||
		strings.Contains(string(wire), "legacy_") || strings.Contains(string(wire), `\ufffd`) {
		t.Fatal("lost local blocker, missed the gap or produced a misleading name")
	}
	again, err := ReadCopyChecks(d.ctx, before, d.major)
	requireCopyEvidence(t, again, err, [4]int{0, 1, 1, 0})
}

// Project only the text that cannot safely be created in a shared catalog.
// PostgreSQL still provides row streams, type codecs and real savepoints.
type encodingRows struct {
	pgx.Tx
	name     string
	identity bool
	missing  bool
}

func (q encodingRows) Begin(ctx context.Context) (pgx.Tx, error) {
	sp, err := q.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	q.Tx = sp
	return q, nil
}

func (q encodingRows) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(sql, "ORDER BY d.oid LIMIT $1"):
		const members = Tag + `SELECT * FROM (VALUES (5::oid,'postgres'::name,true,false),
			(16398::oid,$1::name,true,false)) d ORDER BY 1`
		return q.Tx.Query(ctx, members, q.name)
	case sql == icuCollationSQL:
		const collation = Tag + `SELECT 'term'::text, 'a'::text, 'b'::text, $1::text, 1::bigint`
		if q.identity {
			return q.Tx.Query(ctx, collation, "public.term")
		}
		return q.Tx.Query(ctx, collation, q.name)
	}
	return q.Tx.Query(ctx, sql, args...)
}

func (q encodingRows) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	switch {
	case q.identity && sql == sourceSQL:
		const source = Tag + `SELECT current_setting('server_version_num')::int, $1::text`
		return q.Tx.QueryRow(ctx, source, q.name)
	case sql == copyFileSettingsSQL:
		found, missing := []string{q.name}, []string{}
		if q.missing {
			found, missing = missing, found
		}
		return q.Tx.QueryRow(ctx, Tag+"SELECT $1::text[], false, $2::text[]", found, missing)
	}
	return q.Tx.QueryRow(ctx, sql, args...)
}

// Both opening and closing inventory readers must reject the whole stream,
// so an unreadable name cannot be announced as an addition or rename.
func checkEncodingMembers(t *testing.T, q encodingRows, major int) {
	t.Helper()
	for _, name := range []string{q.name, "raw_\x81\xe9", "west\n\"team"} {
		q.name = name
		members, err := readCopyMembers(t.Context(), q, major)
		if strings.HasPrefix(name, "raw_") {
			if err == nil || len(members) != 0 || strings.Contains(err.Error(), "raw_") {
				t.Errorf("unusable inventory returned %d members and %v", len(members), err)
			}
		} else if err != nil || len(members) != 2 || members[1].Name != name ||
			members[1].OID != 16398 || members[0].Name != "postgres" {
			t.Errorf("valid inventory changed: %+v (%v)", members, err)
		}
	}
}

func checkEncodingText(t *testing.T, q encodingRows, src source) {
	t.Helper()
	id := copyServer{Version: src.versionNum}
	for _, identity := range []bool{false, true} {
		q.identity = identity
		db := copyDB{Name: src.database}
		if identity {
			db.Name = q.name
		}
		c, err := readCopyText(t.Context(), q, db, id)
		if err != nil || c == nil || c.ID != "U5" || !c.Incomplete || c.Status != Unknown ||
			c.Total != 0 || len(c.Rows) != 0 || c.Reason == "" || strings.Contains(c.Reason, "raw_") {
			t.Errorf("U5 mistook raw text for evidence (identity=%v): %+v (%v)", identity, c, err)
		}
	}
	q.identity, q.name = false, "public.term"
	c, err := readCopyText(t.Context(), q, copyDB{Name: src.database}, id)
	if err != nil || c == nil || c.Incomplete || c.Status != Warn || c.Totals["collation"] != 1 ||
		len(c.Rows) != 1 || c.Rows[0]["qualified"] != q.name {
		t.Errorf("lost readable U5 evidence after the gap: %+v (%v)", c, err)
	}
}

func checkEncodingFiles(t *testing.T, q encodingRows) {
	t.Helper()
	for _, missing := range []bool{false, true} {
		q.missing = missing
		c := Check{Status: Pass}
		rows, err := copyStartupFiles(t.Context(), q, []string{stringMode}, &c)
		if err != nil || len(rows) != 0 || !c.Incomplete || c.Status != Unknown ||
			c.Reason == "" || strings.Contains(c.Reason, "raw_") {
			t.Errorf("startup text interpreted before validation: %+v %+v (%v)", c, rows, err)
		}
	}
}
