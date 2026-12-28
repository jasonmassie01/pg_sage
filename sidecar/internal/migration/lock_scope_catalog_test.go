package migration

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// No shared state besides the catalog. TestLockScopeSwapServer checks the server
// independently of the tiny deterministic querier used to pin lookup boundaries.
func TestLockScopeStaleSize(t *testing.T) {
	t.Parallel()
	for _, prefix := range []string{
		"ALTER TABLE app.empty RENAME TO archived; ALTER TABLE app.orders RENAME TO empty;",
		`ALTER TABLE app . "empty" RENAME TO archived; ALTER TABLE app.orders RENAME TO EMPTY;`,
		"DROP TABLE app.empty; CREATE TABLE app.empty AS SELECT 1 AS id;",
		"ALTER TABLE app.empty SET SCHEMA archive; ALTER TABLE stage.empty SET SCHEMA app;",
		"INSERT INTO app.empty(id) VALUES (1);",
		"BEGIN; SAVEPOINT s; INSERT INTO app.empty(id) VALUES (1); RELEASE s; COMMIT;",
	} {
		sql := "SET lock_timeout=500;" + prefix + "ALTER TABLE app.empty ADD k int NOT NULL"
		s := scopeReview(t, &statsQuerier{}, sql)
		if len(s.Hazards) != 1 || s.Hazards[0].RuleID != ruleAddColumnNotNull ||
			s.Hazards[0].SizeKnown || s.Hazards[0].Size != "unknown" ||
			s.Hazards[0].LockLevel != lockAccessExclusive || s.LockTimeoutMissing ||
			s.Verdict == VerdictSafe || s.Note == "" || s.GuardedRewrite != "" {
			t.Errorf("used old catalog facts after %q: %+v", prefix, s)
		}
	}
	for _, prefix := range []string{
		"ALTER TABLE other.empty RENAME TO archived;",
		`ALTER TABLE app."Empty" RENAME TO archived;`,
		"ALTER TABLE app.empty RENAME COLUMN old TO renamed;",
		"BEGIN; ALTER TABLE app.empty RENAME TO archived; ROLLBACK;",
		"BEGIN; SAVEPOINT s; TRUNCATE app.empty; ROLLBACK TO s; COMMIT;",
	} {
		s := scopeReview(t, &statsQuerier{rows: 1}, prefix+"ALTER TABLE app.empty ADD k int NOT NULL")
		if len(s.Hazards) != 1 || !s.Hazards[0].SizeKnown || s.Hazards[0].LiveRows != 1 ||
			s.Verdict != VerdictRisky || !s.LockTimeoutMissing {
			t.Errorf("lost unaffected row evidence after %q: %+v", prefix, s)
		}
	}
}

func TestLockScopeColumnCatalog(t *testing.T) {
	t.Parallel()
	const again = "ALTER TABLE app.orders ALTER COLUMN code TYPE varchar(16)"
	for _, tc := range []struct {
		prefix  string
		rewrite bool
	}{
		{"ALTER TABLE app.orders ALTER COLUMN code TYPE text;", true},
		{`ALTER TABLE "app" . orders ALTER COLUMN "code" TYPE text;`, true},
		{"ALTER TABLE app.orders RENAME COLUMN code TO old;" +
			"ALTER TABLE app.orders ADD code text;", true},
		{"ALTER TABLE orders ALTER COLUMN code TYPE text;", true},
		{"ALTER TABLE app.others ALTER COLUMN code TYPE text;", false},
		{"ALTER TABLE other.orders ALTER COLUMN code TYPE text;", false},
		{"BEGIN; ALTER TABLE app.orders ALTER COLUMN code TYPE text; ROLLBACK;", false},
		{"", false},
	} {
		q := &statsQuerier{rows: 20000, colType: "character varying(8)"}
		sql := tc.prefix + again
		cls, err := ClassifyStatements(context.Background(), q, sql, 170000)
		if err != nil || len(cls.Statements) == 0 {
			t.Fatalf("missing classification for %q: %v", sql, err)
		}
		last := cls.Statements[len(cls.Statements)-1]
		c := findRule(last.Classifications, "ddl_alter_type_rewrite")
		if c == nil || c.RequiresRewrite != tc.rewrite {
			t.Errorf("after %q expected rewrite=%v: %+v", tc.prefix, tc.rewrite, c)
		}
		if strings.Contains(tc.prefix, "TABLE orders ") {
			continue // An unqualified live name needs the real server's namespace lookup.
		}
		s := scopeReview(t, q, sql)
		if len(s.Hazards) != 1 || s.Hazards[0].RequiresRewrite != tc.rewrite ||
			!s.Hazards[0].SizeKnown || s.Hazards[0].LiveRows != 20000 {
			t.Errorf("wrong live type or rows after %q: %+v", tc.prefix, s)
		}
	}
}

func TestLockScopeExistingColumn(t *testing.T) {
	t.Parallel()
	const add = `ALTER TABLE app . orders ADD COLUMN IF NOT EXISTS "Tax" int NOT NULL`
	q := &statsQuerier{rows: 1, colType: "integer"}
	for _, prefix := range []string{"", "CREATE TABLE other.orders(id int);"} {
		s := scopeReview(t, q, prefix+add)
		if len(s.Hazards) != 1 || s.Hazards[0].RuleID != "ddl_alter_table_lock" ||
			s.Verdict != VerdictReview || !s.LockTimeoutMissing || s.GuardedRewrite != "" {
			t.Errorf("the exact existing column should retain just the lock: %+v", s)
		}
	}
	q.failOn, q.err = "format_type", errors.New("attribute lookup interrupted")
	r, err := Review(context.Background(), q, add, ReviewOptions{})
	if !errors.Is(err, ErrCatalogUnavailable) || !strings.Contains(err.Error(), "interrupted") ||
		r.Verdict == VerdictSafe || len(r.Statements) != 1 || r.Statements[0].GuardedRewrite != "" {
		t.Errorf("conditional lookup failure hidden: %+v, %v", r, err)
	}
}

func TestLockScopeSwapServer(t *testing.T) {
	ctx, q, _ := reviewFixture(t)
	pool, _ := requireDB(t)
	const start = "CREATE TABLE review_db.empty(id int); ANALYZE review_db.empty"
	if _, err := pool.Exec(ctx, start); err != nil {
		t.Fatal(err)
	}
	const swap = "ALTER TABLE review_db.empty RENAME TO archived;" +
		"ALTER TABLE review_db.t RENAME TO empty;"
	const add = "ALTER TABLE review_db.empty ADD required text NOT NULL"
	r, err := Review(ctx, q, "SET lock_timeout=500;"+swap+add, ReviewOptions{})
	if err != nil || len(r.Statements) != 4 {
		t.Fatalf("swap review failed: %+v, %v", r, err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout=500;"+swap); err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(ctx, add)
	var failure *pgconn.PgError
	if !errors.As(err, &failure) || failure.Code != "23502" {
		t.Fatalf("expected null violation on the populated replacement, got %v", err)
	}
	s := r.Statements[3]
	if s.Verdict == VerdictSafe || s.Note == "" || len(s.Hazards) != 1 ||
		s.Hazards[0].SizeKnown || s.Hazards[0].RuleID != ruleAddColumnNotNull ||
		s.Hazards[0].LockLevel != lockAccessExclusive || s.LockTimeoutMissing {
		t.Errorf("stale size for a script that fails on the real server: %+v", s)
	}
}
