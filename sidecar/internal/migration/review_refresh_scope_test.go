package migration

import (
	"strings"
	"testing"
)

const reviewDaily = "REFRESH MATERIALIZED VIEW CONCURRENTLY app.daily_sales"

// These concurrent static checks share no database. The live cases verify the
// server's rejection, name resolution, actual locks and failed catalog reads.
func requireRefreshNotice(t *testing.T, st StatementReview, table string) {
	t.Helper()
	if len(st.Annotations) != 1 || st.LockTimeoutMissing || len(st.Hazards) != 0 {
		t.Fatalf("expected only an unscored refresh lock: %+v", st)
	}
	a := st.Annotations[0]
	if a.RuleID != "ddl_refresh_concurrent" || a.Table != table || a.LockLevel != "EXCLUSIVE" ||
		!strings.Contains(a.Description, "wait") || st.GuardedRewrite != "" {
		t.Errorf("refresh lock on %q lost: %+v", table, st)
	}
}

func TestReviewRefreshReadOnly(t *testing.T) {
	t.Parallel()
	for _, start := range []string{
		"BEGIN READ ONLY;",
		"BEGIN READ ONLY; COMMIT AND CHAIN;",
		"BEGIN READ ONLY; ROLLBACK AND CHAIN;",
		"START TRANSACTION READ ONLY; SAVEPOINT a; ROLLBACK TO a;",
		"BEGIN; SET TRANSACTION READ ONLY;",
		"SET SESSION CHARACTERISTICS AS TRANSACTION READ ONLY; BEGIN;",
	} {
		sql := start + reviewDaily + ";COMMIT"
		rep := mustReview(t, nil, sql, ReviewOptions{PGVersion: 19})
		if len(rep.Statements) != strings.Count(sql, ";")+1 {
			t.Fatalf("lost a statement: %+v", rep)
		}
		st := rep.Statements[len(rep.Statements)-2]
		requireRefreshNotice(t, st, "app.daily_sales")
		if rep.ExitCode() != 1 || st.Verdict != VerdictReview ||
			!strings.Contains(st.Note, "read-write") || !strings.Contains(st.Note, "read-only") {
			t.Errorf("after %q expected a read-write warning, exit=%d %+v", start, rep.ExitCode(), st)
		}
	}
	for _, start := range []string{"", "BEGIN READ WRITE;", "BEGIN READ ONLY; COMMIT;",
		"BEGIN READ ONLY; ROLLBACK;", "BEGIN READ ONLY; SET TRANSACTION READ WRITE;"} {
		st := readerSafetyLast(t, start+reviewDaily, 19)
		requireRefreshNotice(t, st, "app.daily_sales")
		if strings.Contains(st.Note, "read-only") || (st.Verdict == VerdictSafe) != parserAvailable {
			t.Errorf("writable control after %q: %+v", start, st)
		}
	}
}

func TestReviewRefreshBlockingReadOnly(t *testing.T) {
	t.Parallel()
	const sql = "BEGIN READ ONLY; REFRESH MATERIALIZED VIEW app.daily_sales"
	for major := 14; major <= 19; major++ {
		st := readerSafetyLast(t, sql, major)
		readerEightNoCopy(t, st)
		if !strings.Contains(st.Note, "read-write") || !st.LockTimeoutMissing ||
			len(st.Hazards) != 1 || st.Hazards[0].LockLevel != lockAccessExclusive ||
			st.Hazards[0].Table != "app.daily_sales" || st.Hazards[0].SafeAlternative != "" {
			t.Errorf("PG%d read-only blocking refresh: %+v", major, st)
		}
	}
}

func TestReviewRefreshNames(t *testing.T) {
	t.Parallel()
	const prefix = "REFRESH MATERIALIZED VIEW CONCURRENTLY "
	for _, name := range []string{"demo.app.daily_sales", "\"Sales.DB\".app.daily_sales"} {
		st := readerSafetyLast(t, prefix+name+" WITH DATA", 19)
		requireRefreshNotice(t, st, strings.ReplaceAll(name, "\"", ""))
		if st.Verdict != VerdictReview || !strings.Contains(strings.ToLower(st.Note), "database") {
			t.Errorf("static review cannot verify the current database: %+v", st)
		}
	}
	for _, name := range []string{`app.U&"daily_sales"`, `app.U&"daily\005Fsales"`,
		`U&"\0061pp".daily_sales`} {
		st := readerSafetyLast(t, prefix+name, 19)
		if parserAvailable {
			requireRefreshNotice(t, st, "app.daily_sales")
			if st.Verdict != VerdictSafe {
				t.Errorf("ordinary decoded target needs no extra warning: %+v", st)
			}
			st = readerSafetyLast(t, reviewDaily+";"+prefix+name, 19)
			if st.Verdict != VerdictReview || !strings.Contains(st.Note, "Recheck") {
				t.Errorf("lost prior refresh for %s: %+v", name, st)
			}
		} else {
			requireRefreshNotice(t, st, "")
			if st.Verdict != VerdictReview || !strings.Contains(st.Note, "target") {
				t.Errorf("uncertain portable name: %+v", st)
			}
		}
	}
	for _, target := range []string{"", "app.", "demo.app.daily_sales.invalid"} {
		st := readerSafetyLast(t, prefix+target, 19)
		if st.Status != StatementUnrecognized || st.Verdict != VerdictReview ||
			st.GuardedRewrite != "" {
			t.Errorf("incomplete target cleared: %+v", st)
		}
	}
}
