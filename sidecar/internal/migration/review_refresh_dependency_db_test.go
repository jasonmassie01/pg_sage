package migration

import (
	"strings"
	"testing"
)

// Only Review reads the supplied migration text. No migration runs.
// The paired fixture remains intact throughout. Real connection, no mocks.
// This exercises per-statement verdicts, independently of the batch exit.
func TestReviewRefreshPriorChange(t *testing.T) {
	ctx, pool := dailyViewFixture(t)
	const earlier = "DROP INDEX app.daily_key;"
	cases := []struct {
		name, prefix string
		available    bool
	}{
		{"unchanged", "", true},
		{"lost", earlier, false},
		{"unqualified", "DROP INDEX IF EXISTS daily_key;", false},
		{"unrelated", "DROP INDEX other.daily_key;", true},
		{"quoted", `DROP INDEX "app"."daily_key";`, false},
		{"later name", "DROP INDEX app.other_key, app.daily_key;", false},
		{"transaction", "BEGIN;" + earlier + "COMMIT;", false},
		{"rollback", "BEGIN;" + earlier + "ROLLBACK;", true},
		{"savepoint", "BEGIN;SAVEPOINT s;" + earlier + "ROLLBACK TO s;", true},
	}
	for _, tc := range cases {
		r, err := Review(ctx, pool, tc.prefix+reviewDaily, ReviewOptions{})
		if err != nil || r.Static || len(r.Statements) == 0 {
			t.Fatalf("%s: connected review failed: %v", tc.name, err)
		}
		st := r.Statements[len(r.Statements)-1]
		if st.Statement != reviewDaily || (st.Verdict == VerdictSafe) !=
			(parserAvailable && tc.available) {
			t.Errorf("%s: stale proof or false alarm: %+v", tc.name, st)
		}
		if parserAvailable && !tc.available && !strings.Contains(st.Note, "unique") {
			t.Errorf("%s: missing reason: %+v", tc.name, st)
		}
	}
	mustExecAll(t, ctx, pool, "CREATE UNIQUE INDEX second_key ON app.daily_sales(id)")
	r, err := Review(ctx, pool, earlier+reviewDaily, ReviewOptions{})
	if err != nil || len(r.Statements) != 2 ||
		(r.Statements[1].Verdict == VerdictSafe) != parserAvailable {
		t.Errorf("a second key remains valid: %+v %v", r, err)
	}
}
