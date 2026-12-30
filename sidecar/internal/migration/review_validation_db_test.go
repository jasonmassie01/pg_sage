//go:build cgo

package migration

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/catalogread"
)

// The same name can denote a fresh, unvalidated constraint. A successful
// validation is the transition that permits a no-op verdict, not a row estimate.
func TestValidationCatalogTransitions(t *testing.T) {
	ctx, q, _ := reviewFixture(t)
	pool, _ := requireDB(t)
	run := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatalf("fixture: %v", err)
		}
	}
	validationReview(t, q, checkAgain, "not found")
	run("ALTER TABLE review_db.t ADD CONSTRAINT positive CHECK (id > 5) NOT VALID")
	validationReview(t, q, checkAgain, "existing")
	if _, err := pool.Exec(ctx, checkAgain); err == nil {
		t.Fatal("expected the retained violations to fail validation")
	} else {
		requireNineRejected(t, err, "23514")
	}
	run("DELETE FROM review_db.t WHERE id <= 5")
	validationReview(t, q, checkAgain, "existing")
	run(checkAgain)
	validationSafe(t, q, checkAgain)
	run(checkAgain)
	run("ALTER TABLE review_db.t DROP CONSTRAINT positive")
	run("ALTER TABLE review_db.t ADD CONSTRAINT positive UNIQUE (id)")
	validationReview(t, q, checkAgain, "unique")
}

func TestValidationCatalogNamesAndLocks(t *testing.T) {
	ctx, q, _ := reviewFixture(t)
	pool, _ := requireDB(t)
	const create = `ALTER TABLE review_db.t ADD CONSTRAINT "a . "" b" CHECK (c > 0)`
	const quoted = `ALTER TABLE ONLY review_db.t VALIDATE CONSTRAINT "a . "" b"`
	if _, err := pool.Exec(ctx, create); err != nil {
		t.Fatal(err)
	}
	validationSafe(t, q, quoted)
	validationReview(t, q, strings.Replace(quoted, "a .", "A .", 1), "not found")
	validationReview(t, q, strings.Replace(quoted, "review_db.t", "review_db.z", 1), "table")
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer readerEightRollback(t, ctx, tx)
	if _, err = tx.Exec(ctx, "LOCK TABLE review_db.t IN SHARE UPDATE EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	validationReview(t, q, quoted, "lock")
}

func TestValidationCatalogScope(t *testing.T) {
	ctx, q, _ := reviewFixture(t)
	pool, _ := requireDB(t)
	long := strings.Repeat("a", 63)
	name := pgx.Identifier{long}.Sanitize()
	ddl := "ALTER TABLE review_db.t ADD CONSTRAINT " + name + " CHECK (id > 0)"
	if _, err := pool.Exec(ctx, ddl); err != nil {
		t.Fatal(err)
	}
	sql := "ALTER TABLE review_db.t VALIDATE CONSTRAINT " + long
	validationSafe(t, q, sql)
	validationReview(t, q, sql+"b", "name")
	if _, err := pool.Exec(ctx, "CREATE TABLE review_db.child () INHERITS (review_db.t)"); err != nil {
		t.Fatal(err)
	}
	validationReview(t, q, sql, "inherit")
}

func validationSafe(t *testing.T, q catalogread.Querier, sql string) {
	t.Helper()
	rep, err := Review(t.Context(), q, sql, ReviewOptions{})
	if err != nil || rep.ExitCode() != 0 || len(rep.Statements) != 1 {
		t.Fatalf("proven validation: %+v %v", rep, err)
	}
	s := rep.Statements[0]
	if s.Verdict != VerdictSafe || len(s.Hazards) != 0 || len(s.Annotations) != 1 ||
		s.Annotations[0].LockLevel != lockShareUpdateExclusive ||
		!strings.Contains(s.Annotations[0].Description, "already valid") ||
		s.Annotations[0].SafeAlternative == "" || s.GuardedRewrite != "" {
		t.Fatalf("lost the no-op reason or maintenance lock: %+v", s)
	}
}

func validationReview(t *testing.T, q catalogread.Querier, sql, why string) {
	t.Helper()
	rep, err := Review(t.Context(), q, sql, ReviewOptions{})
	if err != nil || rep.ExitCode() != 1 || len(rep.Statements) != 1 {
		t.Fatalf("%q must be reviewed: %+v %v", sql, rep, err)
	}
	h := onlyHazard(t, rep, "ddl_validate_constraint")
	if !strings.Contains(strings.ToLower(h.Description), why) || h.SafeAlternative == "" ||
		h.LockLevel != lockShareUpdateExclusive || rep.Statements[0].GuardedRewrite != "" {
		t.Fatalf("%q needs reason %q and a next step: %+v", sql, why, h)
	}
}
