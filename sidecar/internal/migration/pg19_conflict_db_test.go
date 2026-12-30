package migration

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/catalogread"
	"github.com/pg-sage/sidecar/internal/testdb"
)

const conflictReviewID = "dml_conflict_select"

// TestReviewConcurrent exercises shared use. This fixture owns one connection.
func TestPG19ConflictLint(t *testing.T) {
	conn, err := pgx.Connect(t.Context(), testdb.CreateDatabase(t, "conflict_review"))
	if err != nil {
		t.Fatalf("connect to review fixture: %v", err)
	}
	defer func() {
		if err := conn.Close(t.Context()); err != nil {
			t.Errorf("close review fixture: %v", err)
		}
	}()
	if _, err := conn.Exec(t.Context(), `CREATE SCHEMA app;
		CREATE TABLE app.items (id integer PRIMARY KEY, v text NOT NULL);
		INSERT INTO app.items VALUES (1, 'old');
		ANALYZE app.items`); err != nil {
		t.Fatalf("create review fixture: %v", err)
	}
	version, before := conflictReviewSnapshot(t, conn)
	q := catalogread.New(conn, catalogread.Default())
	q.Done = func(_ context.Context, read catalogread.ReadStat) {
		if strings.Contains(strings.ToUpper(read.SQL), "INSERT INTO") {
			t.Error("review sent the input INSERT to the database")
		}
	}
	locks := []string{"", "FOR KEY SHARE", "FOR SHARE", "FOR NO KEY UPDATE", "FOR UPDATE"}
	for _, lock := range locks {
		checkConflictForms(t, q, version, lock)
	}
	checkConflictBatch(t, q, version)
	checkConflictControls(t, q, version)
	if v, after := conflictReviewSnapshot(t, conn); v != version || after != before {
		t.Errorf("review changed the fixture: (%d, %s) -> (%d, %s)", version, before, v, after)
	}
}

// Check the contents and tuple identity even if a write left the same value.
func conflictReviewSnapshot(t *testing.T, conn *pgx.Conn) (int, string) {
	t.Helper()
	const query = `SELECT current_setting('server_version_num')::int,
		string_agg(id::text || ':' || v, ',' ORDER BY id), min(xmin::text || '/' || ctid::text)
		FROM app.items`
	var version int
	var rows, tuple string
	if err := conn.QueryRow(t.Context(), query).Scan(&version, &rows, &tuple); err != nil {
		t.Fatalf("read review fixture: %v", err)
	}
	if version < 140000 || rows != "1:old" || tuple == "" {
		t.Fatalf("unexpected review fixture: version %d, rows %q, tuple %q", version, rows, tuple)
	}
	return version, tuple
}

func readConflictReview(t *testing.T, q catalogread.Reader, version int, sql string) Report {
	t.Helper()
	rep, err := Review(t.Context(), q, sql, ReviewOptions{})
	if err != nil || rep.Static || rep.PGVersion != version {
		t.Fatalf("connected review of %q: version %d, static %v, error %v",
			sql, rep.PGVersion, rep.Static, err)
	}
	for _, st := range rep.Statements {
		if strings.Contains(st.Statement, "'new'") || strings.Contains(st.Statement, "'old'") {
			t.Errorf("statement retained a literal: %q", st.Statement)
		}
	}
	return rep
}

func checkConflictForms(t *testing.T, q catalogread.Reader, version int, lock string) {
	t.Helper()
	forms := []struct{ values, predicate string }{
		{"(1,'new')", ""},
		{"(1,'new')", " WHERE items.v <> excluded.v"},
		{"(1,'new')", " WHERE items.id > 2"},
		{"(1,'old')", ""},
		{"(2,'new')", " WHERE false"},
	}
	for _, f := range forms {
		sql := "INSERT INTO app.items VALUES " + f.values + " ON CONFLICT (id) DO SELECT " +
			lock + f.predicate + " RETURNING id, v;"
		rep := readConflictReview(t, q, version, sql)
		if len(rep.Statements) != 1 || rep.Verdict != VerdictReview || rep.ExitCode() != 1 {
			t.Errorf("expected a single review for %q, got %+v", sql, rep)
			continue
		}
		checkConflictStatement(t, rep.Statements[0], version, lock, f.predicate != "")
	}
	plain := "SELECT id, v FROM app.items WHERE id = 1 " + lock
	checkNoConflictClaim(t, readConflictReview(t, q, version, plain))
}

func checkConflictStatement(t *testing.T, st StatementReview, version int, lock string,
	where bool) {
	t.Helper()
	if !parserAvailable || version < 190000 {
		checkUnsupportedConflict(t, st)
		return
	}
	if st.Status != StatementKnown || st.Verdict != VerdictReview || len(st.Hazards) != 1 ||
		st.GuardedRewrite != "" || st.LockTimeoutMissing || len(st.Annotations) != 0 {
		t.Errorf("want one known conflict hazard without a rewrite or annotation: %+v", st)
		return
	}
	mode := lock
	if mode == "" {
		mode = "no explicit row lock"
	}
	want := "ON CONFLICT DO SELECT can insert a new row. On conflict, it requests " + mode + "."
	if where && lock == "" {
		want += " WHERE can suppress the returned row."
	} else if where {
		want += " WHERE can suppress the returned row while the row stays locked."
	}
	h := st.Hazards[0]
	if h.RuleID != conflictReviewID || h.Verdict != VerdictReview || h.Table != "app.items" ||
		h.LockLevel != "ROW EXCLUSIVE" || h.RequiresRewrite {
		t.Errorf("%q: expected %q and review of app.items, got %+v", st.Statement, want, h)
	}
	checkDataEvidence(t, st, h, want, "Check the unique arbiter, SELECT rights and RETURNING result. "+
		"Test both insert and conflict paths with concurrent writers before relying on row locks.")
}

// In both batches every statement after the first can see rows changed by
// a previous statement. Never reuse measurements taken before those writes.
func checkDataEvidence(t *testing.T, st StatementReview, h Hazard, want, alternative string) {
	t.Helper()
	const recheck = "Recheck the size and target after the earlier change to this table or its rows."
	if st.Index > 1 {
		want += " " + recheck
		alternative = ""
		if h.SizeKnown || h.Size != "unknown" || h.LiveRows != 0 || h.TableSizeBytes != 0 ||
			!strings.Contains(st.Note, recheck) {
			t.Errorf("stale table measurements after a write: %+v", st)
		}
	} else if !h.SizeKnown || h.LiveRows != 1 || h.TableSizeBytes <= 0 {
		t.Errorf("missing live table measurements: %+v", h)
	}
	if h.Description != want || h.SafeAlternative != alternative {
		t.Errorf("%q: expected %q and %q, got %+v", st.Statement, want, alternative, h)
	}
}

// An unfinished comment does not erase the hazard on the visible prefix.
// Keep the input warning and withhold specific advice, including any rewrite.
func incompleteDataReview(rep Report, rule, table string) bool {
	if rep.InputWarning == "" || rep.Verdict != VerdictReview || rep.ExitCode() != 1 ||
		len(rep.Statements) != 1 {
		return false
	}
	st := rep.Statements[0]
	if st.Verdict != VerdictReview || st.GuardedRewrite != "" || st.LockTimeoutMissing ||
		len(st.Annotations) != 0 {
		return false
	}
	minimum, description := 170000, caStop
	if rule == conflictReviewID {
		minimum = 190000
		description = "A missing row is inserted. On a conflict the existing row may be locked."
	}
	if !parserAvailable || rep.PGVersion < minimum {
		return st.Status == StatementUnrecognized && len(st.Hazards) == 0
	}
	if st.Status != StatementKnown || len(st.Hazards) != 1 {
		return false
	}
	h := st.Hazards[0]
	return h.RuleID == rule && h.Verdict == VerdictReview && h.LockLevel == "ROW EXCLUSIVE" &&
		h.Table == table && h.SizeKnown && h.LiveRows == 1 && h.TableSizeBytes > 0 &&
		!h.RequiresRewrite && h.SafeAlternative == "" && h.Description == description
}

func checkConflictBatch(t *testing.T, q catalogread.Reader, version int) {
	t.Helper()
	const sql = `INSERT INTO app.items VALUES (2, 12::text) ON CONFLICT (id)
		DO /* lock */ SeLeCt FoR ShArE WHERE items.id > 2 RETURNING id;
		INSERT INTO app.items VALUES (1, 23::text) ON CONFLICT (id) DO SELECT RETURNING v;`
	rep := readConflictReview(t, q, version, sql)
	if len(rep.Statements) != 2 || rep.Verdict != VerdictReview || rep.ExitCode() != 1 {
		t.Errorf("expected two separate conflict reviews: %+v", rep)
		return
	}
	checkConflictStatement(t, rep.Statements[0], version, "FOR SHARE", true)
	checkConflictStatement(t, rep.Statements[1], version, "", false)
	if rep.Statements[0].Line != 1 || rep.Statements[1].Line != 3 {
		t.Errorf("unexpected statement lines: %+v", rep.Statements)
	}
}

func checkConflictControls(t *testing.T, q catalogread.Reader, version int) {
	t.Helper()
	const head = "INSERT INTO app.items VALUES (1,'new') ON CONFLICT "
	const action = head + "(id) DO SELECT"
	for _, sql := range []string{
		action,
		head + "DO SELECT RETURNING id",
		action + " FOR NO UPDATE RETURNING id",
		action + " FOR KEY UPDATE RETURNING id",
		action + " FOR SHARE FOR UPDATE RETURNING id",
		action + " WHERE RETURNING id",
		action + " RETURNING",
		action + " RETURNING id +",
		action + " RETURNING id /*",
		"INSERT INTO VALUES (1,'new') ON CONFLICT (id) DO SELECT RETURNING id",
	} {
		rep := readConflictReview(t, q, version, sql)
		if len(rep.Statements) != 1 || rep.Verdict != VerdictReview || rep.ExitCode() != 1 {
			t.Errorf("malformed %q should require review: %+v", sql, rep)
			continue
		}
		if strings.HasSuffix(sql, "/*") {
			if !incompleteDataReview(rep, conflictReviewID, "app.items") {
				t.Errorf("unfinished comment needs review of the visible conflict: %+v", rep)
			}
			continue
		}
		checkUnsupportedConflict(t, rep.Statements[0])
	}
	for _, sql := range []string{
		head + "(id) DO NOTHING RETURNING id",
		"INSERT INTO app.items VALUES (2,'new') ON CONFLICT (id) DO NOTHING RETURNING id",
		"SELECT 'ON CONFLICT (id) DO SELECT FOR SHARE RETURNING id'",
		`SELECT id AS "ON CONFLICT (id) DO SELECT RETURNING id" FROM app.items`,
		"SELECT $$ON CONFLICT (id) DO SELECT RETURNING id$$",
		"INSERT INTO app.items VALUES (2,'new') /* ON CONFLICT (id) DO SELECT */ RETURNING id",
	} {
		checkNoConflictClaim(t, readConflictReview(t, q, version, sql))
	}
	rep, err := Review(t.Context(), catalogread.Reader{}, action+" RETURNING id", ReviewOptions{})
	if !errors.Is(err, ErrCatalogUnavailable) || len(rep.Statements) != 0 {
		t.Errorf("missing version read should stop review: report %+v, error %v", rep, err)
	}
}

func checkUnsupportedConflict(t *testing.T, st StatementReview) {
	t.Helper()
	if st.Status != StatementUnrecognized || st.Verdict != VerdictReview ||
		len(st.Hazards) != 0 || st.GuardedRewrite != "" {
		t.Errorf("unsupported conflict action needs review without specific advice: %+v", st)
	}
}

func checkNoConflictClaim(t *testing.T, rep Report) {
	t.Helper()
	if len(rep.Statements) != 1 {
		t.Errorf("expected one control statement: %+v", rep)
	}
	for _, st := range rep.Statements {
		for _, h := range st.Hazards {
			if h.RuleID == conflictReviewID ||
				strings.Contains(h.Description, "DO SELECT can insert") {
				t.Errorf("conflict advice on unrelated SQL: %+v", st)
			}
		}
	}
}
