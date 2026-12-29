package migration

import (
	"context"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/catalogread"
)

const (
	renameDailyKey = "ALTER INDEX app.daily_key RENAME TO sales_key;"
	dropSalesKey   = "DROP INDEX app.sales_key;"
	ensureDailyKey = "CREATE UNIQUE INDEX IF NOT EXISTS daily_key ON app.daily_sales(id);"
)

// All scripts go only to Review. Check every refresh, including those later rolled back.
// Empty input and catalog cancellation are covered by TestReviewInvalidInput and
// TestReviewRefreshLiveNames. Parallel tests here use independent disposable fixtures.
func reviewRefreshList(t *testing.T, ctx context.Context, q catalogread.Querier,
	sql string, eligible ...bool,
) {
	t.Helper()
	r, err := Review(ctx, q, sql, ReviewOptions{})
	if err != nil || r.Static || len(r.Statements) != strings.Count(sql, ";")+1 {
		t.Fatalf("connected review of %q: %+v %v", sql, r, err)
	}
	seen := 0
	for _, st := range r.Statements {
		if st.Statement != reviewDaily {
			continue
		}
		if seen == len(eligible) {
			t.Fatalf("extra refresh in %q: %+v", sql, st)
		}
		requireRefreshNotice(t, st, "app.daily_sales")
		want := VerdictReview
		if eligible[seen] && parserAvailable {
			want = VerdictSafe
		}
		if st.Verdict != want || parserAvailable && !eligible[seen] &&
			!strings.Contains(st.Note, "unique") {
			t.Errorf("%q statement %d: want %s, got %+v", sql, st.Index, want, st)
		}
		seen++
	}
	if seen != len(eligible) {
		t.Errorf("%q: want %d refreshes, saw %d", sql, len(eligible), seen)
	}
}

func TestReviewRefreshLists(t *testing.T) {
	t.Parallel()
	ctx, pool := dailyViewFixture(t)
	for _, tc := range []struct {
		prefix   string
		eligible bool
	}{
		{"", true},
		{"DROP SCHEMA IF EXISTS scratch, app CASCADE;", false},
		{`DROP SCHEMA IF EXISTS "scratch,app", "App" CASCADE;`, true},
		{`DROP SCHEMA IF EXISTS scratch, U&"\0061pp" CASCADE;`, false},
		{`DROP INDEX IF EXISTS other.U&"spare", app.daily_key;`, false},
		{`DROP INDEX IF EXISTS app.U&"spare", other.daily_key;`, true},
		{`DROP INDEX IF EXISTS app.spare, app.U&"daily\005Fkey";`, false},
		{`DROP INDEX IF EXISTS other.U&"bad\00XY", app.daily_key;`, false},
		{`DROP MATERIALIZED VIEW IF EXISTS other.U&"spare", app.daily_sales;`, false},
		{renameDailyKey, true},
		{ensureDailyKey, true},
		{renameDailyKey + "DROP INDEX IF EXISTS app.daily_key;", true},
		{renameDailyKey + "DROP INDEX IF EXISTS other.sales_key;", true},
		{renameDailyKey + dropSalesKey, false},
		{renameDailyKey + "DROP INDEX IF EXISTS sales_key;", false},
		{renameDailyKey + `ALTER INDEX app.sales_key RENAME TO "new.key";` +
			`DROP INDEX app."new.key";`, false},
		{"DROP INDEX app.daily_key;" + ensureDailyKey, false},
	} {
		reviewRefreshList(t, ctx, pool, tc.prefix+reviewDaily, tc.eligible)
	}
}

func TestReviewRefreshListsHistory(t *testing.T) {
	t.Parallel()
	ctx, pool := dailyViewFixture(t)
	const loss = renameDailyKey + dropSalesKey
	const again = "DROP INDEX IF EXISTS app.spare;" + reviewDaily
	const prefix = "DROP INDEX IF EXISTS app.a, app.b, app.c;"
	reviewRefreshList(t, ctx, pool, "BEGIN;"+loss+"COMMIT;"+reviewDaily, false)
	reviewRefreshList(t, ctx, pool, prefix+"BEGIN;DROP INDEX app.daily_key;"+reviewDaily+
		";ROLLBACK;"+again, false, true)
	reviewRefreshList(t, ctx, pool, "BEGIN;"+renameDailyKey+"SAVEPOINT s;"+dropSalesKey+
		reviewDaily+";ROLLBACK TO s;"+again+";ROLLBACK TO s;"+dropSalesKey+reviewDaily,
		false, true, false)
	reviewRefreshList(t, ctx, pool, "BEGIN;SAVEPOINT s;"+loss+reviewDaily+
		";ROLLBACK TO s;DROP INDEX IF EXISTS app.sales_key;"+reviewDaily, false, true)
	reviewRefreshList(t, ctx, pool, "BEGIN;DROP SCHEMA IF EXISTS scratch, app CASCADE;"+
		reviewDaily+";ROLLBACK;"+again, false, true)
}

func TestReviewRefreshListsAlternate(t *testing.T) {
	t.Parallel()
	ctx, pool := dailyViewFixture(t)
	// Fixture setup only. The same two keys are present for both reviews.
	mustExecAll(t, ctx, pool, "CREATE UNIQUE INDEX second_key ON app.daily_sales(id)")
	const loss = renameDailyKey + dropSalesKey
	reviewRefreshList(t, ctx, pool, loss+reviewDaily, true)
	reviewRefreshList(t, ctx, pool, loss+"DROP INDEX app.second_key;"+reviewDaily, false)
}
