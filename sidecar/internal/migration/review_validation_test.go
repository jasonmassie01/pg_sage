//go:build cgo

package migration

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const checkAgain = "ALTER TABLE review_db.t VALIDATE CONSTRAINT positive"

// A disabled or failed catalog lookup cannot remove the original lock hazard.
// The database-backed tests cover changes to the catalog and competing sessions.
func TestValidationNeedsProof(t *testing.T) {
	t.Parallel()
	q := &statsQuerier{failOn: "pg_constraint", err: errors.New("missing catalog snapshot")}
	rep, err := Review(t.Context(), q, checkAgain, ReviewOptions{})
	if !errors.Is(err, ErrCatalogUnavailable) || !strings.Contains(err.Error(), "missing catalog") ||
		rep.ExitCode() != 1 || len(rep.Statements[0].Hazards) != 1 {
		t.Fatalf("catalog failure lost or cleared: %+v, %v", rep, err)
	}
	for _, sql := range []string{checkAgain, checkAgain + ", VALIDATE CONSTRAINT missing",
		checkAgain + "; " + checkAgain, checkAgain + " /*", checkAgain + ", ADD b int",
		"ALTER TABLE other.review_db.t VALIDATE CONSTRAINT positive",
		"ALTER TABLE review_db.t VALIDATE CONSTRAINT " + strings.Repeat("x", 64)} {
		got := mustReview(t, nil, sql, ReviewOptions{})
		if got.ExitCode() == 0 {
			t.Errorf("static proof for %q: %+v", sql, got)
		}
	}
}

func TestValidationCatalogIsOptionalForOtherForms(t *testing.T) {
	t.Parallel()
	q := &statsQuerier{failOn: "pg_constraint", err: errors.New("unexpected proof request")}
	for _, sql := range []string{checkAgain + ", VALIDATE CONSTRAINT bad",
		"ALTER TABLE review_db.t DROP CONSTRAINT positive; " + checkAgain,
		"ALTER TABLE other.review_db.t VALIDATE CONSTRAINT positive",
		checkAgain + " /*", checkAgain + ", ADD c integer"} {
		rep, err := Review(context.Background(), q, sql, ReviewOptions{})
		if err != nil || rep.ExitCode() == 0 || len(rep.Statements) == 0 {
			t.Errorf("unsafe scope %q: %+v %v", sql, rep, err)
		}
	}
}
