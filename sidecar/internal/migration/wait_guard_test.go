package migration

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/catalogread"
)

// Timeouts and prior catalog changes are scoped to this batch only. Parallel
// stress lives in TestReviewConcurrent. Real catalog controls run at the end.
func TestWaitGuardSavepointBoundary(t *testing.T) {
	t.Parallel()
	for _, q := range []string{
		"SET lock_timeout=100; BEGIN; SET LOCAL lock_timeout=0;" +
			"SAVEPOINT étape; ROLLBACK TO étape;",
		"SET lock_timeout=100; BEGIN; SET LOCAL lock_timeout=0;" +
			`SAVEPOINT"deep"; ROLLBACK TO"deep";`,
		"BEGIN; PREPARE q AS SELECT 1; SET lock_timeout=100; ROLLBACK;",
	} {
		r := mustReview(t, nil, q+"ALTER TABLE app.t ADD c int", ReviewOptions{})
		s := r.Statements[len(r.Statements)-1]
		if !s.LockTimeoutMissing || s.Verdict == VerdictSafe {
			t.Errorf("unbounded lock after %s: %+v", q, s)
		}
	}
}

func TestWaitGuardNoSQL(t *testing.T) {
	t.Parallel()
	for _, q := range []string{
		"CREATE INDEX ix ON app.t(id) /*",
		"SET search_path=other; ALTER TABLE t ADD x int",
		"ALTER TABLE app.t ADD qty app.qty NOT NULL",
		"ALTER TABLE app.t ADD COLUMN IF NOT EXISTS x double precision DEFAULT random()",
		"ALTER TABLE app.t ADD COLUMN IF NOT EXISTS x int NOT NULL",
	} {
		r := mustReview(t, nil, q, ReviewOptions{})
		s := r.Statements[len(r.Statements)-1]
		if s.GuardedRewrite != "" || r.ExitCode() == 0 {
			t.Errorf("unsafe standalone advice for %s: %q", q, s.GuardedRewrite)
		}
		for _, h := range s.Hazards {
			if strings.HasPrefix(h.SafeAlternative, "CREATE INDEX") {
				t.Errorf("executable suggestion on uncertain input: %q", h.SafeAlternative)
			}
		}
	}
}

func TestWaitGuardScopeEnd(t *testing.T) {
	ctx, q, _ := reviewFixture(t)
	for _, stmt := range []string{
		"BEGIN; SET LOCAL search_path=other; COMMIT;",
		"BEGIN; SET search_path=other; ROLLBACK;",
	} {
		r, err := Review(ctx, q, stmt+"ALTER TABLE t ADD z int", ReviewOptions{})
		if err != nil || len(r.Statements) != 4 || r.Statements[3].Verdict == VerdictSafe {
			t.Errorf("expired path must not hide later lock: %+v, %v", r, err)
		}
	}
	reviewAfterRename(t, ctx, q)
}

func reviewAfterRename(t *testing.T, ctx context.Context, q catalogread.Querier) {
	t.Helper()
	const change = "BEGIN; ALTER TABLE review_db.t RENAME COLUMN id TO old_id;" +
		"ALTER TABLE review_db.t ADD COLUMN IF NOT EXISTS id int NOT NULL; ROLLBACK;"
	r, err := Review(ctx, q, change, ReviewOptions{RowThreshold: 50000})
	if err != nil && !errors.Is(err, ErrCatalogUnavailable) {
		t.Fatal(err)
	}
	if len(r.Statements) != 4 || len(r.Statements[2].Hazards) == 0 {
		t.Fatalf("missing conditional ADD: %+v", r)
	}
	s := r.Statements[2]
	if s.Verdict != VerdictRisky || strings.Contains(s.Hazards[0].Description, "already exists") {
		t.Fatalf("pre-batch evidence used after rename: %+v", s)
	}
}

func TestWaitGuardTempScope(t *testing.T) {
	ctx, q, _ := reviewFixture(t)
	for _, ddl := range []string{
		"CREATE TEMP TABLE t (id int); ",
		"CREATE TEMPORARY TABLE t AS SELECT 1 AS x; ",
		"CREATE LOCAL TEMP TABLE t (LIKE review_db.t); ",
	} {
		r, err := Review(ctx, q, ddl+"ALTER TABLE t ADD x int", ReviewOptions{})
		if !errors.Is(err, ErrCatalogUnavailable) || len(r.Statements) != 2 ||
			r.Statements[1].GuardedRewrite != "" {
			t.Errorf("temporary name can shadow permanent t: %+v, %v", r, err)
		}
	}
}

func TestWaitGuardNoMalformedRewrite(t *testing.T) {
	r := mustReview(t, nil, "ALTER TABLE app.t ADD c int NOT NULL trailing_syntax", ReviewOptions{})
	s := r.Statements[0]
	if s.Status != StatementUnrecognized || s.GuardedRewrite != "" || len(s.Hazards) == 0 {
		t.Errorf("want evidence only for unrecognized column option: %+v", s)
	}
}
