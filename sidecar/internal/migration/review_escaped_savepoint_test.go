package migration

import (
	"strings"
	"testing"
)

// This changes only local wait settings in a transaction that is rolled back.
// The migration with the view change is reviewed without executing it.
func TestReviewSavepointEscapedName(t *testing.T) {
	ctx, pool := dailyViewFixture(t)
	for _, tc := range []struct {
		create, back string
		missing      bool
	}{
		{`SAVEPOINT U&"savepoint!0061" UESCAPE '!'`, "ROLLBACK TO savepointa", true},
		{"SAVEPOINT savepoint", "ROLLBACK TO savepoint", false},
		{"SAVEPOINT savepoint", "RELEASE savepoint; ROLLBACK TO savepointa", false},
	} {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		const first = "SET LOCAL lock_timeout=80; SAVEPOINT savepointa;"
		body := " SET LOCAL lock_timeout=0; "
		if !tc.missing {
			body = ""
		}
		sql := first + body + tc.create + "; SET LOCAL lock_timeout=10; " + tc.back
		var actual string
		if _, err = tx.Exec(ctx, sql); err == nil {
			err = tx.QueryRow(ctx, "SHOW lock_timeout").Scan(&actual)
		}
		if closeErr := tx.Rollback(ctx); closeErr != nil {
			t.Error(closeErr)
		}
		if err != nil || (actual == "0") != tc.missing || (actual == "80ms") == tc.missing {
			t.Errorf("%s: server returned %q with %v", tc.back, actual, err)
			continue
		}
		s := readerSafetyLast(t, "BEGIN; "+sql+"; ALTER TABLE app.t ADD c int", 19)
		if s.LockTimeoutMissing != tc.missing {
			t.Errorf("%s: lock evidence differs from %q: %+v", tc.back, actual, s)
		}
	}
}

func TestReviewRefreshEscapedSavepoint(t *testing.T) {
	ctx, pool := dailyViewFixture(t)
	const change = "REFRESH MATERIALIZED VIEW app.daily_sales WITH NO DATA; "
	const alias = `SAVEPOINT U&"savepoint!0061" UESCAPE '!'; `
	const back = "ROLLBACK TO savepointa; "
	for _, sql := range []string{
		change + alias + back,
		change + alias + "SET LOCAL lock_timeout=1; " + back,
		change + alias + `ROLLBACK TO U&"savepoint!0061" UESCAPE '!'; `,
	} {
		rep, err := Review(ctx, pool, "BEGIN; SAVEPOINT savepointa; "+sql+reviewDaily, ReviewOptions{})
		if err != nil || rep.Static || len(rep.Statements) < 5 {
			t.Fatalf("review: %+v err=%v", rep, err)
		}
		last := rep.Statements[len(rep.Statements)-1]
		if last.Verdict == VerdictSafe || !strings.Contains(last.Note, "Recheck") {
			t.Errorf("view change lost for %s: %+v", sql, last)
		}
	}
}
