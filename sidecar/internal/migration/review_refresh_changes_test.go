package migration

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Parallel static scripts exercise the same reader with independent savepoints.
// The portable reader cannot resolve Unicode escapes and must stay conservative.
func TestReviewRefreshScopedUnicode(t *testing.T) {
	t.Parallel()
	const first = `REFRESH MATERIALIZED VIEW CONCURRENTLY app.U&"daily\005Fsales"`
	for _, next := range []string{nineMat, "REFRESH MATERIALIZED VIEW CONCURRENTLY app.weekly"} {
		st := readerSafetyLast(t, first+";"+next, 19)
		if parserAvailable && (st.Verdict != VerdictSafe || strings.Contains(st.Note, "Recheck")) {
			t.Errorf("an unrelated view was invalidated: %+v", st)
		}
		if !parserAvailable && (st.Verdict != VerdictReview || !strings.Contains(st.Note, "Recheck")) {
			t.Errorf("the unresolved target should remain uncertain: %+v", st)
		}
	}
	same := readerSafetyLast(t, first+";"+reviewDaily, 19)
	requireRefreshNotice(t, same, "app.daily_sales")
	if !strings.Contains(same.Note, "Recheck") || same.Verdict != VerdictReview {
		t.Errorf("lost the change to this exact view: %+v", same)
	}
	restored := readerSafetyLast(t, "BEGIN; SAVEPOINT a;"+first+";ROLLBACK TO a;"+reviewDaily, 19)
	if strings.Contains(restored.Note, "Recheck") ||
		(restored.Verdict == VerdictSafe) != parserAvailable {
		t.Errorf("rollback failed to restore the original evidence: %+v", restored)
	}
}

// Use the database assigned by the fixture. Review still never runs caller SQL.
// TestReviewRefreshLiveNames separately covers a mismatch and a canceled lookup.
func TestReviewRefreshScopedDatabase(t *testing.T) {
	ctx, pool := dailyViewFixture(t)
	mustExecAll(t, ctx, pool, "CREATE MATERIALIZED VIEW app.mv AS SELECT 2 AS id",
		"CREATE UNIQUE INDEX mv_key ON app.mv(id)")
	var db string
	if err := pool.QueryRow(ctx, "SELECT current_database()").Scan(&db); err != nil || db == "" {
		t.Fatalf("database name: %v", err)
	}
	first := "REFRESH MATERIALIZED VIEW CONCURRENTLY " +
		pgx.Identifier{db}.Sanitize() + ".app.daily_sales;"
	for _, next := range []string{nineMat, reviewDaily} {
		rep, err := Review(ctx, pool, first+next, ReviewOptions{})
		if err != nil || rep.Static || len(rep.Statements) != 2 {
			t.Fatalf("qualified review: %+v %v", rep, err)
		}
		requireRefreshNotice(t, rep.Statements[0], db+".app.daily_sales")
		last := rep.Statements[1]
		if strings.Contains(last.Note, "Recheck") != (next == reviewDaily) ||
			(last.Verdict == VerdictSafe) != (parserAvailable && next == nineMat) {
			t.Errorf("check only the modified view: %+v", last)
		}
	}
}
