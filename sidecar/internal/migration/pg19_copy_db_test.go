package migration

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/catalogread"
	"github.com/pg-sage/sidecar/internal/testdb"
)

const (
	copyReviewStart  = "COPY app.items FROM STDIN WITH ("
	copyReviewIgnore = "ON_ERROR IGNORE can skip entire rows with conversion errors."
	copyReviewNull   = "ON_ERROR SET_NULL can replace invalid fields with NULL and keep the row."
	copyReviewSilent = " LOG_VERBOSITY SILENT suppresses conversion notices."
	copyReviewOne    = " REJECT_LIMIT 1 aborts the load if more than 1 row is rejected."
	copyReviewTwo    = " REJECT_LIMIT 2 aborts the load if more than 2 rows are rejected."
	copyReviewStop   = " A missing field or a constraint violation can still stop the load."
	copyReviewAdvice = "Load a staging table first. Check header lines, rejected rows, " +
		"null counts and constraints against the input."
)

// TestReviewConcurrent covers parallel callers. This test owns one connection.
func TestPG19CopyInputReview(t *testing.T) {
	conn, err := pgx.Connect(t.Context(), testdb.CreateDatabase(t, "copy_input_review"))
	if err != nil {
		t.Fatalf("connect to COPY review fixture: %v", err)
	}
	defer func() {
		if err := conn.Close(t.Context()); err != nil {
			t.Errorf("close COPY review fixture: %v", err)
		}
	}()
	if _, err := conn.Exec(t.Context(), `CREATE SCHEMA app;
		CREATE TABLE app.items (id integer PRIMARY KEY, a integer, b integer);
		INSERT INTO app.items VALUES (0, 7, 8);
		ANALYZE app.items`); err != nil {
		t.Fatalf("create COPY review fixture: %v", err)
	}
	version, before := copyReviewSnapshot(t, conn)
	q := &copyReviewCatalog{
		t: t, version: version, reader: catalogread.New(conn, catalogread.Default()),
	}
	for _, tc := range copyReviewCases() {
		q.check(copyReviewStart+tc.options+");", tc.minimum, tc.effect)
	}
	q.checkBatch()
	q.checkRefusals()
	q.checkControls()
	if v, after := copyReviewSnapshot(t, conn); v != version || after != before {
		t.Errorf("review changed fixture: (%d, %s) -> (%d, %s)", version, before, v, after)
	}
}

func copyReviewSnapshot(t *testing.T, conn *pgx.Conn) (int, string) {
	t.Helper()
	const sql = `SELECT current_setting('server_version_num')::int, count(*),
		count(*) FILTER (WHERE id = 0 AND a = 7 AND b = 8), min(xmin::text || '/' || ctid::text)
		FROM app.items`
	var version, rows, seed int
	var tuple string
	if err := conn.QueryRow(t.Context(), sql).Scan(&version, &rows, &seed, &tuple); err != nil {
		t.Fatalf("read COPY review fixture: %v", err)
	}
	if version < 140000 || rows != 1 || seed != 1 || tuple == "" {
		t.Fatalf("bad fixture: version %d, rows %d, seed %d, tuple %q", version, rows, seed, tuple)
	}
	return version, tuple
}

// Check both catalog interfaces before dispatch, including bound arguments.
type copyReviewCatalog struct {
	t           *testing.T
	reader      catalogread.Reader
	version     int
	versionRead bool
	statsRead   bool
}

var copyReviewWords = regexp.MustCompile(
	`(?i)\b(COPY|STDIN|STDOUT|ON_ERROR|SET_NULL|LOG_VERBOSITY|REJECT_LIMIT)\b`)

func (q *copyReviewCatalog) inspect(sql string, args []any) {
	q.t.Helper()
	if copyReviewWords.MatchString(sql) || copyReviewWords.MatchString(fmt.Sprint(args)) {
		q.t.Fatal("input COPY or its options reached the catalog reader")
	}
	lower := strings.ToLower(sql)
	q.versionRead = q.versionRead || strings.Contains(lower, "server_version_num")
	q.statsRead = q.statsRead || strings.Contains(lower, "reltuples")
}

func (q *copyReviewCatalog) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q.inspect(sql, args)
	return q.reader.Query(ctx, sql, args...)
}

func (q *copyReviewCatalog) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	q.inspect(sql, args)
	return q.reader.QueryRow(ctx, sql, args...)
}

func (q *copyReviewCatalog) review(sql string, count int) Report {
	q.t.Helper()
	q.versionRead, q.statsRead = false, false
	rep, err := Review(q.t.Context(), q, sql, ReviewOptions{})
	if err != nil || rep.Static || rep.PGVersion != q.version || !q.versionRead {
		q.t.Fatalf("connected review of %q: version %d, read %v, static %v, error %v",
			sql, rep.PGVersion, q.versionRead, rep.Static, err)
	}
	if len(rep.Statements) != count {
		q.t.Fatalf("review of %q: expected %d statements, got %+v", sql, count, rep)
	}
	return rep
}

type copyReviewCase struct {
	minimum int
	options string
	effect  string
}

func copyReviewCases() []copyReviewCase {
	const ignore = "FORMAT csv, ON_ERROR ignore"
	const null = "FORMAT csv, ON_ERROR set_null"
	const twoLines = "FORMAT csv, HEADER 2, ON_ERROR "
	return []copyReviewCase{
		{17, "ON_ERROR ignore", copyReviewIgnore},
		{17, "FORMAT text, ON_ERROR ignore", copyReviewIgnore},
		{17, ignore, copyReviewIgnore},
		{17, ignore + ", LOG_VERBOSITY verbose", copyReviewIgnore},
		{17, "FORMAT csv, HEADER true, ON_ERROR ignore", copyReviewIgnore},
		{18, ignore + ", LOG_VERBOSITY silent", copyReviewIgnore + copyReviewSilent},
		{18, ignore + ", REJECT_LIMIT 1", copyReviewIgnore + copyReviewOne},
		{18, ignore + ", REJECT_LIMIT 2", copyReviewIgnore + copyReviewTwo},
		{18, "REJECT_LIMIT 2, LOG_VERBOSITY silent, ON_ERROR ignore, FORMAT csv",
			copyReviewIgnore + copyReviewSilent + copyReviewTwo},
		{19, "ON_ERROR set_null", copyReviewNull},
		{19, "FORMAT text, ON_ERROR set_null", copyReviewNull},
		{19, null, copyReviewNull},
		{19, null + ", LOG_VERBOSITY verbose", copyReviewNull},
		{19, null + ", LOG_VERBOSITY silent", copyReviewNull + copyReviewSilent},
		{19, twoLines + "set_null", copyReviewNull},
		{19, twoLines + "set_null, LOG_VERBOSITY verbose", copyReviewNull},
		{19, twoLines + "set_null, LOG_VERBOSITY silent", copyReviewNull + copyReviewSilent},
		{19, twoLines + "ignore", copyReviewIgnore},
		{19, twoLines + "ignore, LOG_VERBOSITY silent, REJECT_LIMIT 2",
			copyReviewIgnore + copyReviewSilent + copyReviewTwo},
	}
}

func (q *copyReviewCatalog) check(sql string, minimum int, effect string) {
	q.t.Helper()
	rep := q.review(sql, 1)
	if rep.Verdict != VerdictReview || rep.ExitCode() != 1 {
		q.t.Errorf("%q must require review, got %+v", sql, rep)
	}
	q.checkStatement(rep.Statements[0], minimum, effect)
}

func (q *copyReviewCatalog) checkStatement(st StatementReview, minimum int, effect string) {
	q.t.Helper()
	if st.Verdict != VerdictReview || st.GuardedRewrite != "" ||
		st.LockTimeoutMissing || len(st.Annotations) != 0 {
		q.t.Errorf("expected review without a rewrite or lock timeout advice: %+v", st)
	}
	if minimum == 0 || q.version < minimum*10000 || !parserAvailable {
		if st.Status != StatementUnrecognized || len(st.Hazards) != 0 {
			q.t.Errorf("unsupported COPY on %d received specific advice: %+v", q.version, st)
		}
		return
	}
	if st.Status != StatementKnown || len(st.Hazards) != 1 {
		q.t.Errorf("expected one COPY input hazard on %d: %+v", q.version, st)
		return
	}
	h := st.Hazards[0]
	if h.RuleID != "copy_input" || h.Table != "app.items" || h.LockLevel != "ROW EXCLUSIVE" ||
		h.RequiresRewrite || h.Verdict != VerdictReview || (st.Index == 1 && !q.statsRead) {
		q.t.Errorf("expected analyzed app.items and a row exclusive input hazard: %+v", h)
	}
	checkDataEvidence(q.t, st, h, effect+copyReviewStop, copyReviewAdvice)
}

func (q *copyReviewCatalog) checkBatch() {
	const sql = `COPY app.items FROM STDIN WITH (ON_ERROR set_null, LOG_VERBOSITY silent);
		COPY app.items FROM STDIN WITH (ON_ERROR ignore, REJECT_LIMIT 1);
		COPY app.items FROM STDIN WITH (ON_ERROR /* conversion */ IgNoRe);`
	rep := q.review(sql, 3)
	if q.statsRead != (parserAvailable && q.version >= 190000) {
		q.t.Errorf("only the PG19 first statement can use the initial row count: %+v", rep)
	}
	if rep.Verdict != VerdictReview || rep.ExitCode() != 1 {
		q.t.Errorf("expected review of the COPY batch, got %+v", rep)
	}
	for i, st := range rep.Statements {
		if st.Index != i+1 || st.Line != i+1 {
			q.t.Errorf("wrong location for COPY statement %d: %+v", i+1, st)
		}
	}
	q.checkStatement(rep.Statements[0], 19, copyReviewNull+copyReviewSilent)
	q.checkStatement(rep.Statements[1], 18, copyReviewIgnore+copyReviewOne)
	q.checkStatement(rep.Statements[2], 17, copyReviewIgnore)
}

func (q *copyReviewCatalog) checkRefusals() {
	for _, opts := range []string{
		"ON_ERROR set_null, REJECT_LIMIT 2",
		"REJECT_LIMIT 1, ON_ERROR set_null, LOG_VERBOSITY silent",
		"ON_ERROR ignore, REJECT_LIMIT 0",
		"ON_ERROR ignore, REJECT_LIMIT -1",
		"ON_ERROR ignore, REJECT_LIMIT 1.5",
		"ON_ERROR ignore, REJECT_LIMIT",
		"REJECT_LIMIT 2",
		"ON_ERROR stop, REJECT_LIMIT 1",
		"ON_ERROR ignore, REJECT_LIMIT 2, REJECT_LIMIT 2",
		"ON_ERROR ignore, LOG_VERBOSITY noisy",
		"ON_ERROR ignore, LOG_VERBOSITY verbose, LOG_VERBOSITY verbose",
		"ON_ERROR ignore, LOG_VERBOSITY 'default'",
		"ON_ERROR ignore, LOG_VERBOSITY 'unknown'",
		"ON_ERROR 'set_null'",
		"ON_ERROR ignore, ON_ERROR set_null",
		"ON_ERROR typo",
		"ON_ERROR",
		"ON_ERROR ignore, UNKNOWN_OPTION true",
		"FORMAT binary, ON_ERROR ignore",
		"FORMAT binary, ON_ERROR set_null",
		"FORMAT json, ON_ERROR set_null",
		"FORMAT csv, FORMAT text, ON_ERROR ignore",
		"FORMAT csv, HEADER -1, ON_ERROR ignore",
		"FORMAT csv, HEADER 2, HEADER 2, ON_ERROR set_null",
	} {
		q.check(copyReviewStart+opts+");", 0, "")
	}
	q.check(copyReviewStart+"ON_ERROR ignore", 0, "")
	rep := q.review(copyReviewStart+"ON_ERROR ignore) /*", 1)
	if !incompleteDataReview(rep, "copy_input", "app.items") {
		q.t.Errorf("unfinished comment needs review of the visible COPY: %+v", rep)
	}
	q.check(copyReviewStart+"ON_ERROR set_null) WHERE id > 0", 0, "")
	q.check("COPY app.items TO STDOUT WITH (ON_ERROR ignore)", 0, "")
}

func (q *copyReviewCatalog) checkControls() {
	for _, sql := range []string{
		"COPY app.items FROM STDIN",
		copyReviewStart + "FORMAT csv, HEADER true)",
		copyReviewStart + "ON_ERROR stop)",
		"COPY app.items TO STDOUT WITH (FORMAT csv)",
		"COPY app.items FROM STDIN /* ON_ERROR set_null */",
		"SELECT 'COPY app.items FROM STDIN WITH (ON_ERROR ignore)'",
	} {
		st := q.review(sql, 1).Statements[0]
		for _, h := range st.Hazards {
			if strings.Contains(h.Description, "ON_ERROR IGNORE") ||
				strings.Contains(h.Description, "ON_ERROR SET_NULL") ||
				strings.Contains(h.Description, "LOG_VERBOSITY SILENT") {
				q.t.Errorf("conversion warning for unrelated input %q: %+v", sql, h)
			}
		}
	}
	sql := copyReviewStart + "FORMAT csv, ON_ERROR ignore)"
	rep, err := Review(q.t.Context(), catalogread.Reader{}, sql, ReviewOptions{})
	if !errors.Is(err, ErrCatalogUnavailable) || len(rep.Statements) != 0 {
		q.t.Errorf("missing version must stop review: report %+v, error %v", rep, err)
	}
}
