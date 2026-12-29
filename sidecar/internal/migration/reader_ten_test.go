package migration

import (
	"strings"
	"testing"
)

// Pure script checks run concurrently. Separate real server checks below the
// same test prefix exercise physical rewrites, lock conflicts and SQLSTATE.
func TestReaderTenRefresh(t *testing.T) {
	t.Parallel()
	for major := 14; major <= 19; major++ {
		st := readerSafetyLast(t, nineMat, major)
		if len(st.Annotations) != 1 || st.LockTimeoutMissing ||
			(st.Verdict == VerdictSafe) != parserAvailable {
			t.Errorf("PG%d concurrent lock missing or status changed: %+v", major, st)
		} else {
			a := st.Annotations[0]
			if a.Table != "app.mv" || !strings.Contains(a.Description, "EXCLUSIVE") ||
				strings.Contains(a.Description, "ACCESS EXCLUSIVE") ||
				!strings.Contains(a.Description, "wait") || !strings.Contains(a.Description, "read") {
				t.Errorf("PG%d concurrent refresh conflict: %+v", major, a)
			}
		}
		plain := readerSafetyLast(t, "REFRESH MATERIALIZED VIEW app.mv", major)
		if len(plain.Hazards) != 1 || plain.Hazards[0].LockLevel != lockAccessExclusive {
			t.Errorf("blocking refresh warning: %+v", plain)
			continue
		}
		for _, advice := range []string{plain.Hazards[0].SafeAlternative, plain.GuardedRewrite} {
			if !strings.Contains(advice, "populated") || !strings.Contains(advice, "unique") ||
				!strings.Contains(advice, "all rows") {
				t.Errorf("PG%d incomplete concurrent advice %q", major, advice)
			}
		}
	}
}

const tenChange = "ALTER TABLE app.lines ALTER COLUMN total SET EXPRESSION AS (qty * price)"

func TestReaderTenSetExpression(t *testing.T) {
	t.Parallel()
	for major := 14; major <= 19; major++ {
		for _, sql := range []string{tenChange,
			"ALTER TABLE app.lines ALTER total SET EXPRESSION AS (qty + 1)",
			tenChange + ", ALTER COLUMN qty DROP NOT NULL"} {
			st := readerSafetyLast(t, sql, major)
			readerEightNoCopy(t, st)
			if st.Status != StatementUnrecognized {
				t.Errorf("PG%d unverified generation target is known: %+v", major, st)
			}
			if major < 17 {
				continue
			}
			if len(st.Hazards) == 0 || st.Hazards[0].LockLevel != lockAccessExclusive ||
				!st.Hazards[0].RequiresRewrite || !st.LockTimeoutMissing ||
				st.Hazards[0].Table != "app.lines" {
				t.Errorf("PG%d missing possible rewrite: %+v", major, st)
				continue
			}
			msg := strings.ToLower(st.Hazards[0].Description)
			if !strings.Contains(msg, "stored") || major >= 18 && !strings.Contains(msg, "virtual") {
				t.Errorf("PG%d unclear rewrite conditions: %q", major, msg)
			}
		}
	}
}

func TestReaderTenAddedGeneration(t *testing.T) {
	t.Parallel()
	const prefix = "ALTER TABLE app.lines ADD COLUMN sample float8 GENERATED ALWAYS AS "
	for _, kind := range []string{" STORED", " VIRTUAL", ""} {
		for _, expr := range []string{"(random())", "(qty + random())", "(unresolved(qty))",
			"(sample + 1)", "((SELECT 1))", "(qty / 0)"} {
			st := readerSafetyLast(t, prefix+expr+kind, 19)
			readerEightNoCopy(t, st)
			if len(st.Hazards) != 1 || st.Hazards[0].LockLevel != lockAccessExclusive ||
				st.Hazards[0].RequiresRewrite != (kind == " STORED") {
				t.Errorf("lost generated lock or kind: %+v", st)
			}
		}
		st := readerSafetyLast(t, prefix+"(qty + 1)"+kind, 19)
		if (st.Status == StatementKnown) != parserAvailable || len(st.Hazards) != 1 ||
			st.Hazards[0].RequiresRewrite != (kind == " STORED") {
			t.Errorf("lost ordinary generated form: %+v", st)
		}
	}
}

func TestReaderTenCreateSequence(t *testing.T) {
	t.Parallel()
	const create = "CREATE SEQUENCE app.invoice_no "
	for major := 14; major <= 19; major++ {
		for _, opts := range []string{"CACHE 0", "CACHE -1", "CACHE", "CACHE 1 CACHE 2",
			"CACHE 9223372036854775808", "INCREMENT 0", "MINVALUE 3 MAXVALUE 3",
			"MINVALUE 5 START 4", "START 7 MAXVALUE 6", "CACHE 1.5"} {
			readerEightNoCopy(t, readerSafetyLast(t, create+opts, major))
		}
		for _, sql := range []string{create + "CACHE 1", create + "CACHE 002",
			create + "INCREMENT BY -1", create + "MINVALUE 0 START 0 MAXVALUE 2",
			"CREATE SEQUENCE app.cache", "CREATE SEQUENCE app.\"CACHE 0\" CACHE 1"} {
			if st := readerSafetyLast(t, sql, major); st.Verdict != VerdictSafe {
				t.Errorf("PG%d valid option: %+v", major, st)
			}
		}
	}
}

func TestReaderTenRepack(t *testing.T) {
	t.Parallel()
	for sql, topLevel := range map[string]bool{
		"REPACK":                                        true,
		"REPACK USING INDEX":                            true,
		"REPACK (CONCURRENTLY OFF)":                     true,
		"REPACK (ANALYZE) app.orders":                   true,
		"REPACK (ANALYSE) app.orders(region)":           true,
		"REPACK (ANALYSE 1, CONCURRENTLY 0) app.orders": true,
		"REPACK (CONCURRENTLY) app.orders":              true,
		"REPACK (CONCURRENTLY OFF) app.orders":          false,
		"REPACK (ANALYZE FALSE) app.orders":             false,
		"REPACK (ANALYSE OFF) app.orders":               false,
		"REPACK app.\"concurrently\"":                   false,
	} {
		st := readerSafetyLast(t, "BEGIN;"+sql, 19)
		readerEightNoCopy(t, st)
		if !parserAvailable {
			continue
		}
		if st.Status != StatementKnown || len(st.Hazards) != 1 ||
			!st.Hazards[0].RequiresRewrite || st.Hazards[0].LockLevel != lockAccessExclusive ||
			strings.Contains(st.Note, "outside the transaction") != topLevel {
			t.Errorf("effective options or transaction eligibility: %+v", st)
		}
	}
	for _, sql := range []string{"REPACK (ANALYSE, ANALYZE) app.orders",
		"REPACK (ANALYSE FALSE) app.orders(region)", "REPACK (ANALYSE)"} {
		st := readerSafetyLast(t, sql, 19)
		if st.Status != StatementUnrecognized || st.GuardedRewrite != "" {
			t.Errorf("unverified option combination admitted: %+v", st)
		}
	}
}
