package executor

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// schema-upgrade-02: a top-level (CONCURRENTLY) migration step that fails
// goes through the remnant handler. When it provably left nothing behind
// its attempt settles as failed with an action row, so an identical retry
// runs; only a step that may have left its own index stays indeterminate.

func uniqueIndexStep() MigrationStep {
	return MigrationStep{Kind: "create_unique_index", TopLevel: true, Evidence: "ev_top",
		SQL:       "CREATE UNIQUE INDEX CONCURRENTLY probe_idx ON public.migration_probe(id)",
		Statement: 30 * time.Second, Lock: 500 * time.Millisecond}
}

type migrationAttempts struct{ failed, open, recorded int }

func readMigrationAttempts(t *testing.T, ctx context.Context,
	pool *pgxpool.Pool) migrationAttempts {
	t.Helper()
	var n migrationAttempts
	err := pool.QueryRow(ctx, `SELECT
 count(*) FILTER (WHERE state='failed' AND action_id IS NOT NULL),
 count(*) FILTER (WHERE state IN ('indeterminate','executed_but_unrecorded')),
 count(*) FILTER (WHERE state='recorded' AND action_id IS NOT NULL)
 FROM sage.execution_attempt WHERE effect_kind='migration'`).
		Scan(&n.failed, &n.open, &n.recorded)
	if err != nil {
		t.Fatalf("read migration attempts: %v", err)
	}
	return n
}

func probeIndexExists(t *testing.T, ctx context.Context, pool *pgxpool.Pool) bool {
	t.Helper()
	var exists bool
	if err := pool.QueryRow(ctx, "SELECT to_regclass('public.probe_idx') IS NOT NULL").
		Scan(&exists); err != nil {
		t.Fatalf("look up probe_idx: %v", err)
	}
	return exists
}

// A lock_timeout on the build's first lock registers nothing: the attempt
// settles as failed and the same step runs once the lock is free.
func TestMigrationTopLevelFailureSettlesWhenNothingRemains(t *testing.T) {
	ctx := t.Context()
	pool := concDB(t)
	mustExec(t, pool, ctx, `CREATE TABLE public.migration_probe(id int);
 INSERT INTO public.migration_probe VALUES (1), (2)`)
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(ctx,
		"LOCK TABLE public.migration_probe IN SHARE UPDATE EXCLUSIVE MODE"); err != nil {
		t.Fatalf("hold the table: %v", err)
	}
	step := uniqueIndexStep()
	err = ApplyMigration(ctx, pool, step)
	if err == nil || errors.Is(err, ErrIndeterminate) || !IsLockNotAvailable(err) {
		t.Fatalf("lock timeout before the build registered = %v, want a settled failure", err)
	}
	if n := readMigrationAttempts(t, ctx, pool); n.failed != 1 || n.open != 0 {
		t.Fatalf("attempts %+v, want one failed and none open", n)
	}
	if probeIndexExists(t, ctx, pool) {
		t.Fatal("nothing was left behind")
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release: %v", err)
	}
	if err := ApplyMigration(ctx, pool, step); err != nil {
		t.Fatalf("identical retry: %v", err)
	}
	if n := readMigrationAttempts(t, ctx, pool); n.recorded != 1 || n.open != 0 {
		t.Fatalf("attempts after the retry %+v, want one recorded", n)
	}
}

// A build on a table that does not exist registers nothing either.
func TestMigrationTopLevelMissingTableIsNotIndeterminate(t *testing.T) {
	ctx := t.Context()
	pool := concDB(t)
	err := ApplyMigration(ctx, pool, uniqueIndexStep())
	if err == nil || errors.Is(err, ErrIndeterminate) {
		t.Fatalf("missing table = %v, want a settled failure", err)
	}
	if n := readMigrationAttempts(t, ctx, pool); n.failed != 1 || n.open != 0 {
		t.Fatalf("attempts %+v, want one failed and none open", n)
	}
}

// A build that registered its index and then failed leaves an INVALID
// index the handler cannot drop while a writer still holds the table: the
// attempt stays indeterminate and the error names it.
func TestMigrationTopLevelRemnantLeftStaysIndeterminate(t *testing.T) {
	ctx := t.Context()
	pool := concDB(t)
	mustExec(t, pool, ctx, `CREATE TABLE public.migration_probe(id int);
 INSERT INTO public.migration_probe VALUES (1), (2)`)
	writer, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = writer.Rollback(context.Background()) }()
	if _, err := writer.Exec(ctx, "INSERT INTO public.migration_probe VALUES (3)"); err != nil {
		t.Fatalf("writer: %v", err)
	}
	err = ApplyMigration(ctx, pool, uniqueIndexStep())
	if !errors.Is(err, ErrIndeterminate) {
		t.Fatalf("build waiting on a writer = %v, want indeterminate", err)
	}
	if n := readMigrationAttempts(t, ctx, pool); n.open != 1 || n.failed != 0 {
		t.Fatalf("attempts %+v, want one open", n)
	}
	if !probeIndexExists(t, ctx, pool) {
		t.Fatal("setup: the build's INVALID index remains")
	}
}
