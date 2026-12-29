package migration

import (
	"strings"
	"testing"
)

func TestReaderHandoffSessionGuards(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{
		"CREATE INDEX orders_day ON app.orders (created_at)",
		"ALTER TABLE app.orders ADD CONSTRAINT by_id FOREIGN KEY (id) REFERENCES app.a(id)",
		"CREATE UNIQUE INDEX id_ix ON app.orders (id)",
	} {
		st := readerSafetyLast(t, "SET lock_timeout='250ms'; "+sql, 19)
		if st.Verdict == VerdictSafe || st.GuardedRewrite != "" {
			t.Errorf("lost source wait bound: %+v", st)
		}
		for _, h := range st.Hazards {
			if executableSafeSQL(h.SafeAlternative) != "" {
				t.Errorf("alternative detached from owner limit: %q", h.SafeAlternative)
			}
		}
	}
	const control = "CREATE INDEX orders_day ON app.orders (created_at)"
	if !strings.Contains(readerSafetyLast(t, control, 19).GuardedRewrite, "INDEX CONCURRENTLY") {
		t.Error("lost a simple guarded concurrent index")
	}
}

func TestReaderHandoffConcurrentIndexInTransaction(t *testing.T) {
	t.Parallel()
	for _, ddl := range []string{
		"CREATE INDEX CONCURRENTLY ix ON app.orders(id)",
		"CREATE UNIQUE INDEX CONCURRENTLY ix ON app.orders(id)",
		"DROP INDEX CONCURRENTLY app.ix",
		"REINDEX INDEX CONCURRENTLY app.ix",
		"VACUUM app.orders",
	} {
		for _, start := range []string{"BEGIN;", "START TRANSACTION;SAVEPOINT s;"} {
			r := mustReview(t, nil, start+ddl+"; COMMIT", ReviewOptions{PGVersion: 19})
			st := r.Statements[len(r.Statements)-2]
			if r.Verdict == VerdictSafe || st.Verdict == VerdictSafe || st.GuardedRewrite != "" {
				t.Errorf("impossible transaction marked safe: %s %+v", ddl, st)
			}
		}
	}
	if !parserAvailable {
		return
	}
	for _, close := range []string{"COMMIT", "ROLLBACK"} {
		st := readerSafetyLast(t, "BEGIN; "+close+"; CREATE INDEX CONCURRENTLY ix ON app.t(x)", 19)
		if st.Verdict != VerdictSafe {
			t.Errorf("after %s: %+v", close, st)
		}
	}
}

func TestReaderHandoffQuotedHelper(t *testing.T) {
	t.Parallel()
	for _, col := range []string{`"2026"`, `"1_code"`, `"` + strings.Repeat("a", 59) + `"`} {
		st := readerSafetyLast(t, "ALTER TABLE app.orders ALTER COLUMN "+col+" SET NOT NULL", 19)
		if st.Verdict == VerdictSafe || strings.Contains(st.GuardedRewrite, "CONSTRAINT 1") ||
			strings.Contains(st.GuardedRewrite, "CONSTRAINT 2") ||
			strings.Contains(st.GuardedRewrite, strings.Repeat("a", 59)+"_not_null") {
			t.Errorf("unsafe helper name for %q: %+v", col, st)
		}
	}
	const build = `CREATE INDEX"orders_day" ON app.orders (created_at)`
	st := readerSafetyLast(t, build, 19)
	if st.Verdict == VerdictSafe {
		t.Errorf("blocking form passed: %+v", st)
	}
	for _, h := range st.Hazards {
		if sql := executableSafeSQL(h.SafeAlternative); sql != "" && !strings.Contains(sql, "CONCURRENTLY") {
			t.Errorf("blocking build offered as remedy: %q", sql)
		}
		if strings.TrimSpace(h.SafeAlternative) == build {
			t.Error("unchanged blocking alternative")
		}
	}
}

func TestReaderHandoffConstraintWords(t *testing.T) {
	t.Parallel()
	for _, q := range []string{
		"CREATE TABLE app.codes (code int, UNIQUE NULLS DISTINCT (code))",
		"CREATE UNIQUE INDEX CONCURRENTLY i ON app.t(code) NULLS DISTINCT",
	} {
		st := readerSafetyLast(t, q, 14)
		if st.Verdict == VerdictSafe || st.GuardedRewrite != "" || st.Status != StatementUnrecognized {
			t.Errorf("PG14 accepts explicit NULLS DISTINCT: %+v", st)
		}
		if parserAvailable && readerSafetyLast(t, q, 15).Verdict != VerdictSafe {
			t.Errorf("PG15 should understand %q", q)
		}
	}
	if !parserAvailable {
		return
	}
	for _, q := range []string{
		"CREATE TABLE app.policy (enforced bool, CHECK (enforced IS NOT NULL))",
		"CREATE TABLE app.policy (x bool, CONSTRAINT enforced CHECK (x))",
		"CREATE TABLE app.policy (enforced bool CHECK (NOT enforced))",
	} {
		if st := readerSafetyLast(t, q, 17); st.Verdict != VerdictSafe {
			t.Errorf("ordinary identifier classified as enforcement syntax: %+v", st)
		}
	}
	for _, qual := range []string{" ENFORCED", " NOT ENFORCED"} {
		q := "CREATE TABLE app.c (x bool, CHECK (x)" + qual + ")"
		if st := readerSafetyLast(t, q, 17); st.Verdict == VerdictSafe {
			t.Errorf("accepted enforcement before PG18: %+v", st)
		}
	}
}
