//go:build cgo

package migration

import (
	"strings"
	"testing"
)

// Tests use a single backend. Parallel review is exercised by TestReviewConcurrent.
func TestGuardAdviceUnknown(t *testing.T) {
	for _, sql := range []string{
		"ALTER TABLE app.orders ADD c int NOT NULL trailing_syntax",
		"ALTER TABLE app.orders ADD c int /*",
		"ALTER TABLE app.orders ADD c int, ADD qty app.qty",
	} {
		r := mustReview(t, nil, sql, ReviewOptions{})
		if r.ExitCode() == 0 || len(r.Statements) != 1 || r.Statements[0].GuardedRewrite != "" {
			t.Errorf("incomplete input must not suggest executable SQL: %+v", r)
		}
	}
}

func TestGuardAdviceSavepoint(t *testing.T) {
	for _, tc := range []struct {
		sql     string
		missing bool
	}{
		{"SET lock_timeout=100; BEGIN; SAVEPOINT s; ROLLBACK TO s;", false},
		{"BEGIN; SET LOCAL lock_timeout=50; SAVEPOINT s; SET LOCAL lock_timeout=0;" +
			"ROLLBACK TO SAVEPOINT s;", false},
		{"BEGIN; SAVEPOINT s; SET lock_timeout=10; ROLLBACK TO s;", true},
		{"BEGIN; SET lock_timeout=10; SAVEPOINT s; RESET ALL; SAVEPOINT s;" +
			"SET lock_timeout=50; ROLLBACK TO s;", true},
		{"BEGIN; SAVEPOINT s; SET lock_timeout=5; RELEASE s; COMMIT;", false},
		{"SET lock_timeout=100; BEGIN; RESET ALL; ROLLBACK;", false},
	} {
		r := mustReview(t, nil, tc.sql+optionalColumnDDL, ReviewOptions{})
		s := r.Statements[len(r.Statements)-1]
		if s.LockTimeoutMissing != tc.missing || (!tc.missing && s.GuardedRewrite != "") {
			t.Errorf("wrong effective wait for %s: %+v", tc.sql, s)
		}
	}
}

func TestGuardAdviceIfAbsent(t *testing.T) {
	ctx, q, _ := reviewFixture(t)
	const prefix = "ALTER TABLE review_db.t ADD COLUMN IF NOT EXISTS "
	for _, tc := range []struct{ col, verdict string }{
		{"id", VerdictReview}, {"brandnew", VerdictRisky}, {`"ID"`, VerdictRisky},
	} {
		r, err := Review(ctx, q, prefix+tc.col+" integer NOT NULL", ReviewOptions{RowThreshold: 50000})
		if err != nil || r.Verdict != tc.verdict || len(r.Statements) != 1 {
			t.Errorf("conditional ADD %s: %v, %+v", tc.col, err, r)
			continue
		}
		s := r.Statements[0]
		if !s.LockTimeoutMissing || len(s.Hazards) != 1 ||
			s.Hazards[0].LockLevel != "ACCESS EXCLUSIVE" {
			t.Errorf("conditional ADD lost the lock: %+v", s)
		}
		if tc.col == "id" && (strings.Contains(s.GuardedRewrite, "UPDATE") ||
			!strings.Contains(strings.ToLower(s.Hazards[0].Description), "already exists")) {
			t.Errorf("no backfill is due on an existing column: %+v", s)
		}
	}
}
