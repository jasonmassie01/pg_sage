package migration

import (
	"strings"
	"testing"
)

// These checks apply to the parser build and the portable reader.
func TestReaderSafetyColumnScope(t *testing.T) {
	t.Parallel()
	const swap = "ALTER TABLE app.t RENAME COLUMN a TO retired;" +
		"ALTER TABLE app.t RENAME COLUMN b TO a;"
	for _, sql := range []string{
		"ALTER TABLE app.t DROP COLUMN a",
		"ALTER TABLE app.t ALTER COLUMN a DROP NOT NULL",
		"CREATE INDEX ix ON app.t(a)",
		"ALTER TABLE app.t ADD CONSTRAINT ck CHECK (a IS NOT NULL)",
	} {
		st := readerSafetyLast(t, swap+sql, 19)
		if st.GuardedRewrite != "" || st.Note == "" || st.Verdict == VerdictSafe {
			t.Errorf("unverified column identity: %+v", st)
		}
	}
	for _, prefix := range []string{swap, "BEGIN;" + swap + "ROLLBACK;"} {
		st := readerSafetyLast(t, prefix+"CREATE INDEX iq ON app.other(a)", 19)
		if !strings.Contains(st.GuardedRewrite, "CONCURRENTLY iq ON app.other") {
			t.Errorf("unrelated relation lost correct advice: %+v", st)
		}
	}
}

func readerSafetyLast(t *testing.T, sql string, major int) StatementReview {
	t.Helper()
	rep := mustReview(t, nil, sql, ReviewOptions{PGVersion: major})
	return rep.Statements[len(rep.Statements)-1]
}

func TestReaderSafetyOwnerBound(t *testing.T) {
	t.Parallel()
	const sql = "SET lock_timeout=100; ALTER TABLE app.t ALTER COLUMN x SET NOT NULL"
	st := readerSafetyLast(t, sql, 19)
	if st.LockTimeoutMissing || st.Verdict == VerdictSafe ||
		(st.GuardedRewrite != "" && !strings.HasPrefix(st.GuardedRewrite, "SET lock_timeout = '100ms';")) {
		t.Errorf("detached timeout or looser wait: %+v", st)
	}
}

func TestReaderSafetySavepoint(t *testing.T) {
	t.Parallel()
	const prefix = "BEGIN; SET LOCAL lock_timeout=100; SAVEPOINT s; SET LOCAL lock_timeout=0;"
	const suffix = "ROLLBACK TO s; ALTER TABLE app.t ADD c int"
	for _, nested := range []string{`SAVEPOINT U&"s";`, `SAVEPOINT U&"\0073";`} {
		st := readerSafetyLast(t, prefix+nested+suffix, 19)
		if !st.LockTimeoutMissing || st.Verdict == VerdictSafe {
			t.Errorf("unsupported savepoint restored an unsafe guard: %+v", st)
		}
	}
	if st := readerSafetyLast(t, prefix+suffix, 19); st.LockTimeoutMissing {
		t.Errorf("ordinary savepoint failed: %+v", st)
	}
}

func TestReaderSafetyDegraded(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{
		"ALTER TABLE app.t ADD CONSTRAINT ck CHECK (id>0) NOT ENFORCED",
		"ALTER TABLE app.t ADD CONSTRAINT uq UNIQUE(id, valid_at WITHOUT OVERLAPS)",
		"CREATE TABLE app.c (id int, g int GENERATED ALWAYS AS (id+1) VIRTUAL)",
		"CREATE TABLE app.c (id int, g int GENERATED ALWAYS AS (id+1))",
		"CREATE TABLE app.c (id int, CONSTRAINT ck CHECK(id>0) NOT ENFORCED)",
		"CREATE TABLE app.c (id int, UNIQUE NULLS NOT DISTINCT (id))",
	} {
		if _, ok := regexStatement(sql, 140000); ok {
			t.Errorf("parser-free classification claimed %s", sql)
		}
		st := readerSafetyLast(t, sql, 14)
		if st.Verdict == VerdictSafe || st.GuardedRewrite != "" {
			t.Errorf("incompatible syntax approved or rewritten: %+v", st)
		}
	}
}

func TestReaderSafetyRedactedOption(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{
		"REINDEX (CONCURRENTLY 'false') TABLE app.t",
		"REINDEX (CONCURRENTLY no) TABLE app.t",
		"REINDEX (CONCURRENTLY 2) TABLE app.t",
		"REINDEX (CONCURRENTLY false, CONCURRENTLY) TABLE app.t",
	} {
		st := readerSafetyLast(t, sql, 19)
		if st.Verdict == VerdictSafe || st.GuardedRewrite != "" {
			t.Errorf("unknown or conflicting lock option: %+v", st)
		}
	}
	st := readerSafetyLast(t, "REINDEX TABLE CONCURRENTLY app.t", 19)
	if st.Verdict != VerdictSafe || st.GuardedRewrite != "" {
		t.Errorf("known concurrent reindex lost: %+v", st)
	}
}
