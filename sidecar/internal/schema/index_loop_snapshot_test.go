package schema

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// race-3 against a fake session: what the runner runs for every step built
// with the checked index loop. The real-server tests are in
// index_loop_snapshot_db_test.go.
// No concurrent-access test here: the fake records one step's statements.

const progressView = "pg_stat_progress_create_index"

// pendingCatalogDB is a session whose catalog shows no statement done:
// each precheck is answered false for every fact it asks.
type pendingCatalogDB struct{ fakeStepDB }

func (f *pendingCatalogDB) QueryRow(_ context.Context, _ string, args ...any) pgx.Row {
	f.queries++
	if len(args) == 0 {
		return fakeRow{err: errors.New("unexpected query without arguments")}
	}
	kinds, _ := args[0].([]string)
	return fakeRow{present: make([]bool, len(kinds))}
}

func (f *pendingCatalogDB) Begin(context.Context) (pgx.Tx, error) {
	f.begins++
	return pendingCatalogTx{fakeTx: fakeTx{db: &f.fakeStepDB}, db: f}, nil
}

type pendingCatalogTx struct {
	fakeTx
	db *pendingCatalogDB
}

func (t pendingCatalogTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return t.db.QueryRow(ctx, sql, args...)
}

// ranByRunner runs step through runCheckedStep on a session whose catalog
// shows nothing done and returns the SQL it executed, in order.
func ranByRunner(t *testing.T, step migrationStep) string {
	t.Helper()
	db := &pendingCatalogDB{}
	if _, err := runCheckedStep(context.Background(), db, step); err != nil {
		t.Fatalf("step %s: %v", step.name, err)
	}
	if db.begins != 1 || db.commits != 1 {
		t.Fatalf("step %s: %d transactions begun, %d committed; want one",
			step.name, db.begins, db.commits)
	}
	return strings.Join(db.execs, ";\n")
}

// staleBuildChecks returns, for each read of pg_stat_progress_create_index
// in sql, the loop body before it when that body does not clear the
// activity snapshot first.
func staleBuildChecks(sql string) []string {
	var stale []string
	for at := 0; ; {
		i := strings.Index(sql[at:], progressView)
		if i < 0 {
			return stale
		}
		i += at
		body := sql[max(strings.LastIndex(sql[:i], " LOOP"), 0):i]
		if !strings.Contains(body, "pg_stat_clear_snapshot()") {
			stale = append(stale, body)
		}
		at = i + len(progressView)
	}
}

// Every step (race-3): each build check of the checked index loop reads
// the activity of the moment it runs. A step runs in one transaction and
// PostgreSQL keeps the activity it read first until the transaction ends,
// so the runner clears it in each iteration before the check. That holds
// for every released step built with ddlDecisionLedgerIndexLoop and for
// the deferred variant of ddlDecisionLedger (config-04c).
func TestRunCheckedStep_IndexLoopChecksReadFreshActivity(t *testing.T) {
	var steps []migrationStep
	for _, step := range migrationSteps() {
		if strings.Contains(step.sql, progressView) {
			steps = append(steps, step)
		}
	}
	if len(steps) < 13 {
		t.Fatalf("%d steps read %s, want the 13 released steps built with the checked "+
			"index loop", len(steps), progressView)
	}
	variant, ok := deferredVariant(releasedStep(t, "ddlDecisionLedger"),
		[]string{loopFirst})
	if !ok {
		t.Fatal("no deferred variant of ddlDecisionLedger")
	}
	for _, step := range append(steps, variant) {
		ran := ranByRunner(t, step)
		if got, want := strings.Count(ran, progressView),
			strings.Count(step.sql, progressView); got != want || got == 0 {
			t.Errorf("step %s ran %d build checks, want its %d", step.name, got, want)
		}
		for _, body := range staleBuildChecks(ran) {
			t.Errorf("step %s checks for a build on the activity its transaction read "+
				"first; the loop body before the check:\n%s", step.name, body)
		}
	}
}

// Nil/empty: SQL with no build check has no stale check; a check with no
// clear before it in its loop is stale, and one with a clear is not.
func TestStaleBuildChecks_FindsAnUnclearedCheck(t *testing.T) {
	if got := staleBuildChecks(""); len(got) != 0 {
		t.Fatalf("empty SQL: %q", got)
	}
	stale := "FOR x IN SELECT 1 LOOP IF EXISTS (SELECT 1 FROM " + progressView + ")"
	if got := staleBuildChecks(stale); len(got) != 1 {
		t.Fatalf("uncleared check: %q, want one", got)
	}
	fresh := "FOR x IN SELECT 1 LOOP PERFORM pg_catalog.pg_stat_clear_snapshot(); " +
		"IF EXISTS (SELECT 1 FROM " + progressView + ")"
	if got := staleBuildChecks(fresh); len(got) != 0 {
		t.Fatalf("cleared check: %q, want none", got)
	}
	before := "PERFORM pg_catalog.pg_stat_clear_snapshot(); " + stale
	if got := staleBuildChecks(before); len(got) != 1 {
		t.Fatalf("a clear before the loop only: %q, want the check stale", got)
	}
}

// clearLine is the guarded clear: a server that revoked EXECUTE on
// pg_stat_clear_snapshot() from PUBLIC must not fail the step.
const clearLine = `
        BEGIN
            PERFORM pg_catalog.pg_stat_clear_snapshot();
        EXCEPTION WHEN insufficient_privilege THEN NULL;
        END;`

// The released SQL is kept (race-3): the loop template holds the check the
// runner looks for once, a step without the loop runs as released, and a
// step with it runs as released plus one clear per check, nothing else.
func TestWithFreshBuildChecks_ChangesOnlyTheBuildChecks(t *testing.T) {
	if n := strings.Count(ddlDecisionLedgerIndexLoop, loopBuildCheck); n != 1 {
		t.Fatalf("the loop template holds the build check %d times, want once", n)
	}
	if strings.Contains(ddlDecisionLedgerIndexLoop, "pg_stat_clear_snapshot") {
		t.Fatal("the released loop template clears the snapshot itself")
	}
	for _, step := range migrationSteps() {
		ran := withFreshBuildChecks(step.sql)
		checks := strings.Count(step.sql, progressView)
		if n := strings.Count(ran, clearLine); n != checks {
			t.Errorf("step %s: %d clears for %d build checks", step.name, n, checks)
		}
		if back := strings.ReplaceAll(ran, clearLine, ""); back != step.sql {
			t.Errorf("step %s: the runner changed more than its build checks", step.name)
		}
	}
	for _, sql := range []string{"", ddlSchemaMigrations, testColumnStep} {
		if got := withFreshBuildChecks(sql); got != sql {
			t.Errorf("SQL without the loop changed:\n%s\n->\n%s", sql, got)
		}
	}
}
