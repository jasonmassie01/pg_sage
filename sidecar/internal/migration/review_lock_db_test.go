//go:build cgo

package migration

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const optionalColumnDDL = "ALTER TABLE app.orders ADD COLUMN available integer"

func TestLockVerdictRowsAndFailure(t *testing.T) {
	for _, tc := range []struct {
		rows    int64
		before  string
		verdict string
	}{
		{0, "", VerdictReview},
		{9999, "", VerdictReview},
		{10000, "", VerdictRisky},
		{10000, "SET lock_timeout = '1s';", VerdictReview},
		{10000, "SET lock_timeout = '0';", VerdictRisky},
		{10000, "SET lock_timeout = 5; RESET ALL;", VerdictRisky},
	} {
		r := mustReview(t, &statsQuerier{rows: tc.rows}, tc.before+optionalColumnDDL,
			ReviewOptions{})
		if r.Verdict != tc.verdict {
			t.Errorf("%q %d rows: got %+v, want %s", tc.before, tc.rows, r, tc.verdict)
		}
	}
	q := &statsQuerier{failOn: "reltuples", err: errors.New("catalog timed out")}
	r, err := Review(context.Background(), q, optionalColumnDDL, ReviewOptions{})
	if !errors.Is(err, ErrCatalogUnavailable) || !strings.Contains(err.Error(), "timed out") ||
		r.ExitCode() == 0 || r.Verdict == "" {
		t.Errorf("expected specific error and retained lock verdict, got %+v %v", r, err)
	}
}

func TestLockVerdictValidationAndMixedCommands(t *testing.T) {
	for _, suffix := range []string{"VALIDATE CONSTRAINT pending",
		"ADD c int, VALIDATE CONSTRAINT pending", "VALIDATE CONSTRAINT pending, ADD c int"} {
		r := mustReview(t, nil, "ALTER TABLE app.orders "+suffix, ReviewOptions{})
		h := onlyHazard(t, r, "ddl_validate_constraint")
		if r.ExitCode() != 1 || !strings.Contains(h.Description, "fail") || h.RequiresRewrite {
			t.Errorf("validation must describe failure without implying a rewrite: %+v", r)
		}
		if strings.Contains(suffix, ",") && h.LockLevel != lockAccessExclusive {
			t.Errorf("missing stronger lock in %s: %+v", suffix, h)
		}
	}
	ddl := "ALTER TABLE app.orders ADD CONSTRAINT x NOT NULL id NOT VALID"
	r := mustReview(t, nil, ddl, ReviewOptions{PGVersion: 18})
	checkLockReceipt(t, r.Statements[0], lockAccessExclusive)
}

// Real server. All DDL is test-only and rolled back. The client wait graph is exercised
// by the independent contention lab. TestLockVerdictMissingWaitBounds runs in parallel.
func TestLockVerdictAgainstServer(t *testing.T) {
	ctx, q, _ := reviewFixture(t)
	pool, _ := requireDB(t)
	const ddl = "ALTER TABLE review_db.t ADD COLUMN extra integer"
	r, err := Review(ctx, q, ddl, ReviewOptions{})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout='1s'"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, ddl); err != nil {
		t.Fatal(err)
	}
	var exclusive bool
	err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_locks
		WHERE pid = pg_backend_pid() AND relation = 'review_db.t'::regclass
		AND mode = 'AccessExclusiveLock' AND granted)`).Scan(&exclusive)
	if err != nil || !exclusive {
		t.Fatalf("expected server ACCESS EXCLUSIVE lock, got %v, %v", exclusive, err)
	}
	s := r.Statements[0]
	if r.ExitCode() != 2 || !s.LockTimeoutMissing || len(s.Hazards) != 1 ||
		s.Hazards[0].LockLevel != lockAccessExclusive || s.Hazards[0].LiveRows != 20000 ||
		s.Hazards[0].RequiresRewrite || !s.Hazards[0].SizeKnown {
		t.Errorf("lint must report risk on a populated table despite no rewrite: %+v", r)
	}
}
