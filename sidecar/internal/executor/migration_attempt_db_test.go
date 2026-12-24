package executor

import (
	"errors"
	"testing"
	"time"
)

func migrationSample() MigrationStep {
	return MigrationStep{SQL: "ALTER TABLE public.migration_probe " +
		"ADD CONSTRAINT migration_check CHECK (id IS NOT NULL) NOT VALID",
		Kind:     "add_check_not_valid",
		Evidence: "ev_migration", Statement: time.Second * 5, Lock: time.Second}
}

func TestMigrationFencesUnrecordedEffects(t *testing.T) {
	ctx := t.Context()
	step := migrationSample()
	pool := concDB(t)
	mustExec(t, pool, ctx, `CREATE TABLE public.migration_probe(id int);
 CREATE FUNCTION public.block_ledger() RETURNS trigger AS $$
 BEGIN RAISE EXCEPTION 'ledger failed'; END $$ LANGUAGE plpgsql;
 CREATE TRIGGER block_ledger BEFORE INSERT ON sage.action_log FOR EACH ROW
 EXECUTE FUNCTION public.block_ledger()`)
	if err := ApplyMigration(ctx, pool, step); !errors.Is(err, ErrExecutedButUnrecorded) {
		t.Fatalf("post-effect error: %v", err)
	}
	var ok bool
	err := pool.QueryRow(ctx, `SELECT state='executed_but_unrecorded' AND action_id IS NULL
 AND pre_state->>'evidence_id'=$1 AND EXISTS (SELECT FROM pg_constraint
 WHERE conrelid='public.migration_probe'::regclass AND conname='migration_check')
 FROM sage.execution_attempt WHERE effect_kind='migration'`, step.Evidence).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("changed without recoverable receipt: %t %v", ok, err)
	}
	mustExec(t, pool, ctx, "DROP TRIGGER block_ledger ON sage.action_log")
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { errs <- ApplyMigration(ctx, pool, step) }()
	}
	for i := 0; i < 2; i++ {
		if err := <-errs; !errors.Is(err, ErrIndeterminate) {
			t.Fatalf("retried ambiguous DDL: %v", err)
		}
	}
}

func TestMigrationNoEffectWithoutAttempt(t *testing.T) {
	ctx := t.Context()
	pool := concDB(t)
	step := migrationSample()
	if err := ApplyMigration(ctx, nil, step); err == nil {
		t.Fatal("missing connection accepted")
	}
	if err := ApplyMigration(ctx, pool, MigrationStep{}); err == nil {
		t.Fatal("empty step accepted")
	}
	mustExec(t, pool, ctx, `CREATE TABLE public.migration_probe(id int);
 ALTER TABLE sage.execution_attempt ADD CONSTRAINT no_attempt CHECK(false)`)
	err := ApplyMigration(ctx, pool, step)
	var prior bool
	queryErr := pool.QueryRow(ctx, `SELECT NOT EXISTS (SELECT FROM pg_constraint
 WHERE conrelid='public.migration_probe'::regclass AND conname='migration_check')`).Scan(&prior)
	if err == nil || !prior || queryErr != nil {
		t.Fatalf("missing receipt: %v %v %v", err, prior, queryErr)
	}
}

func TestMigrationFailuresAndTopLevelRisk(t *testing.T) {
	ctx := t.Context()
	pool := concDB(t)
	step := migrationSample()
	if err := ApplyMigration(ctx, pool, step); err == nil || errors.Is(err, ErrIndeterminate) {
		t.Fatalf("transactional error: %v", err)
	}
	mustExec(t, pool, ctx, `CREATE TABLE public.migration_probe(id int);
 INSERT INTO public.migration_probe VALUES(1),(1)`)
	step.TopLevel = true
	step.Kind = "create_unique_index"
	step.SQL = "CREATE UNIQUE INDEX CONCURRENTLY probe_idx ON public.migration_probe(id)"
	// The failed build's own INVALID index is dropped by the remnant
	// handler, so the step settles as failed (schema-upgrade-02); a step
	// that may have left its index stays indeterminate (see
	// TestMigrationTopLevelRemnantLeftStaysIndeterminate).
	err := ApplyMigration(ctx, pool, step)
	if err == nil || errors.Is(err, ErrIndeterminate) {
		t.Fatalf("failed unique build: %v", err)
	}
	var ok bool
	err = pool.QueryRow(ctx, `SELECT count(*) FILTER(WHERE state='failed' AND action_id>0)=2
 AND count(*) FILTER(WHERE state='indeterminate')=0
 AND to_regclass('public.probe_idx') IS NULL
 AND bool_and(state<>'failed' OR action_id IS NULL OR EXISTS (SELECT FROM sage.action_log l
   WHERE l.id=action_id AND (NOT (pre_state->>'top_level')::boolean
   OR l.before_state->'remnant_cleanup'->>'outcome'='dropped')))
 FROM sage.execution_attempt WHERE effect_kind='migration'`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("failed build not settled with its cleanup: %v %v", ok, err)
	}
}
