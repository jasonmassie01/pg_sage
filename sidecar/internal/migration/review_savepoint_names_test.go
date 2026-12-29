package migration

import (
	"strings"
	"testing"
)

// The same spelling after TO or RELEASE must not be split into SAVEPOINT
// and a shorter name. No session state crosses a Review call.
func TestReviewSavepointNameBoundary(t *testing.T) {
	t.Parallel()
	const first = "BEGIN; SET LOCAL lock_timeout=100; SAVEPOINT a; SET LOCAL lock_timeout=0;"
	const suffix = "ALTER TABLE app.t ADD c int"
	for _, tc := range []struct {
		sql     string
		missing bool
	}{
		{"SAVEPOINT savepointa; ROLLBACK TO savepointa;", true},
		{"SAVEPOINT savepointa; ROLLBACK WORK TO SAVEPOINT savepointa;", true},
		{"SAVEPOINT sAvEpOiNtA; ROLLBACK TRANSACTION TO savepointa;", true},
		{"SAVEPOINT savepointa; RELEASE savepointa; ROLLBACK TO a;", false},
		{"SAVEPOINT savepointa; RELEASE SAVEPOINT savepointa; ROLLBACK TO a;", false},
		{"SAVEPOINT savepointa; ROLLBACK TO a;", false},
		{"SAVEPOINT savepointa; ROLLBACK TO missing;", true},
		{"SAVEPOINT savepointa; SET LOCAL lock_timeout=20; ROLLBACK TO savepointa;", true},
		{`SAVEPOINT"Long"; SET LOCAL lock_timeout=20; ROLLBACK TO SAVEPOINT"Long";`, true},
		{"SAVEPOINT a; ROLLBACK TO a;", true},
	} {
		s := readerSafetyLast(t, first+tc.sql+suffix, 19)
		if s.LockTimeoutMissing != tc.missing || tc.missing && s.Verdict == VerdictSafe {
			t.Errorf("%s lock_timeout missing=%t: %+v", tc.sql, tc.missing, s)
		}
	}
}

func TestReviewRefreshSavepointNames(t *testing.T) {
	ctx, pool := dailyViewFixture(t)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tx.Rollback(ctx); err != nil {
			t.Error(err)
		}
	}()
	const first = "SET LOCAL lock_timeout=100; SAVEPOINT a; SET LOCAL lock_timeout=0;"
	const back = "SAVEPOINT savepointa; ROLLBACK TO savepointa;"
	if _, err = tx.Exec(ctx, first+back); err != nil {
		t.Fatal(err)
	}
	var actual string
	if err = tx.QueryRow(ctx, "SHOW lock_timeout").Scan(&actual); err != nil || actual != "0" {
		t.Fatalf("server timeout after rollback %q, error %v", actual, err)
	}
	const move = "BEGIN; SAVEPOINT a; REFRESH MATERIALIZED VIEW app.daily_sales WITH NO DATA;"
	for _, end := range []string{back, "SAVEPOINT savepointa; ROLLBACK TO a;", "ROLLBACK;"} {
		rep, err := Review(ctx, pool, move+end+reviewDaily, ReviewOptions{})
		if err != nil || len(rep.Statements) < 4 || rep.Static {
			t.Fatalf("review: %+v err=%v", rep, err)
		}
		last := rep.Statements[len(rep.Statements)-1]
		if (last.Verdict == VerdictSafe) != (parserAvailable && end != back) ||
			strings.Contains(last.Note, "Recheck") != (end == back) {
			t.Errorf("lost or restored a wrong view state for %q: %+v", end, last)
		}
	}
}
