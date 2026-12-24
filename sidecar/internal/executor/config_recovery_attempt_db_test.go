package executor

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/analyzer"
)

// exec-attempts-01: an attempt-backed config change that is written but not
// live (pending a restart, or shadowed when read back) is still the change
// its recovery undoes. Recovery binds to the stored value, not live effect.

// applyConfigFinding runs sql through the real Apply pipeline (an
// attempt-backed policy effect) and returns its action id.
func applyConfigFinding(t *testing.T, ctx context.Context, e *Executor, sql,
	rollback string) int64 {
	t.Helper()
	f := analyzer.Finding{Category: "memory_tuning", ObjectType: "configuration",
		ObjectIdentifier: "instance:exec_attempts_01", Title: "exec-attempts-01",
		RecommendedSQL: sql, RollbackSQL: rollback, ActionRisk: "moderate"}
	e.executeFinding(ctx, f, 0, ActionPolicyDecision{})
	var id int64
	if err := e.pool.QueryRow(ctx, `SELECT id FROM sage.action_log WHERE sql_executed=$1
		ORDER BY id DESC LIMIT 1`, sql).Scan(&id); err != nil {
		t.Fatalf("no action row: %v", err)
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = e.pool.Exec(bg, `DELETE FROM sage.execution_attempt
			WHERE action_id=$1 OR source_action_id=$1`, id)
		_, _ = e.pool.Exec(bg, "DELETE FROM sage.action_log WHERE id=$1", id)
	})
	return id
}

// configRecoveryExecutor is configTestExecutor at a trust level whose
// standing policy admits an operator's rollback.
func configRecoveryExecutor(pool *pgxpool.Pool) *Executor {
	e := configTestExecutor(pool)
	e.cfg.Trust.Level = "advisory"
	return withTestStandingGate(e)
}

func TestConfigRecovery_PendingRestartRollbackRuns(t *testing.T) {
	ctx := context.Background()
	pool := lockAlterSystem(t, ctx, "shared_buffers")
	e := configRecoveryExecutor(pool)
	prior := mustSetting(t, ctx, pool, "shared_buffers")
	if prior.Source != "configuration file" || prior.SourceFile == "" {
		t.Skipf("shared_buffers source %q/%q: test needs a postgresql.conf value "+
			"visible to a superuser", prior.Source, prior.SourceFile)
	}
	const sql = "ALTER SYSTEM SET shared_buffers = '256MB'"
	id := applyConfigFinding(t, ctx, e, sql, "ALTER SYSTEM RESET shared_buffers")
	row := readAction(t, ctx, pool, id)
	if row.Outcome != "applied_pending_restart" || row.Before[attemptKey] == nil {
		t.Fatalf("setup: action = %+v, want an attempt-backed applied_pending_restart", row)
	}
	if err := e.RollbackAction(ctx, id, "undo before the restart"); err != nil {
		t.Fatalf("rollback of a pending-restart change: %v", err)
	}
	row = readAction(t, ctx, pool, id)
	if row.Outcome != "rolled_back" || strings.Contains(row.Reason, "target changed") {
		t.Fatalf("action = %+v, want rolled_back", row)
	}
	deadline := time.Now().Add(5 * time.Second)
	for mustSetting(t, ctx, pool, "shared_buffers").PendingRestart {
		if time.Now().After(deadline) {
			t.Fatal("shared_buffers still pending restart after the rollback")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// overriddenPool is a pool whose sessions shadow name with a client-level
// value, so the live read-back never shows the server-level change.
func overriddenPool(t *testing.T, ctx context.Context, pool *pgxpool.Pool,
	name, value string) *pgxpool.Pool {
	t.Helper()
	cfg := pool.Config()
	cfg.ConnConfig.RuntimeParams[name] = value
	over, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("overridden pool: %v", err)
	}
	t.Cleanup(over.Close)
	return over
}

func TestConfigRecovery_GuardBindsToTheStoredValue(t *testing.T) {
	ctx := context.Background()
	pool := lockAlterSystem(t, ctx, "work_mem")
	const forward = "ALTER SYSTEM SET work_mem = '8MB'"
	if _, err := pool.Exec(ctx, forward); err != nil {
		t.Fatalf("apply: %v", err)
	}
	target, err := configIdentity(ctx, pool, forward)
	if err != nil {
		t.Fatalf("identity: %v", err)
	}
	over := overriddenPool(t, ctx, pool, "work_mem", "16MB")
	if got := mustSetting(t, ctx, over, "work_mem"); got.Setting != "16384" {
		t.Fatalf("setup: live work_mem = %s, want the 16MB override", got.Setting)
	}
	if err := checkConfigRecovery(ctx, over, forward, target); err != nil {
		t.Fatalf("auto.conf holds the forward value; recovery refused: %v", err)
	}
	if _, err := pool.Exec(ctx, "ALTER SYSTEM SET work_mem = '12MB'"); err != nil {
		t.Fatalf("someone else's change: %v", err)
	}
	if err := checkConfigRecovery(ctx, over, forward, target); !errors.Is(err,
		errTargetChanged) {
		t.Fatalf("auto.conf holds another value: %v, want errTargetChanged", err)
	}
	if err := checkConfigRecovery(ctx, over, forward, target+"0"); !errors.Is(err,
		errTargetChanged) {
		t.Fatalf("another incarnation: %v, want errTargetChanged", err)
	}
}

// A refused recovery is checked before the claim: the action keeps its
// outcome instead of reading rollback_failed for a rollback that never ran.
func TestConfigRecovery_RefusalBeforeTheClaimKeepsTheOutcome(t *testing.T) {
	ctx := context.Background()
	pool := lockAlterSystem(t, ctx, "work_mem")
	e := configRecoveryExecutor(pool)
	const sql = "ALTER SYSTEM SET work_mem = '20MB'"
	id := applyConfigFinding(t, ctx, e, sql, "ALTER SYSTEM RESET work_mem")
	// Wait for the zero-window verdict. The recovery precheck must see
	// the real applied state, not the cleanup marker of a closed fixture.
	before := waitOutcome(t, ctx, pool, id)
	if before.Before[attemptKey] == nil {
		t.Fatalf("setup: action = %+v, want attempt-backed", before)
	}
	if _, err := pool.Exec(ctx, "ALTER SYSTEM SET work_mem = '28MB'"); err != nil {
		t.Fatalf("someone else's change: %v", err)
	}
	if _, err := pool.Exec(ctx, "SELECT pg_reload_conf()"); err != nil {
		t.Fatalf("reload: %v", err)
	}
	err := e.RollbackAction(ctx, id, "operator rollback")
	if !errors.Is(err, errTargetChanged) {
		t.Fatalf("rollback over someone else's value = %v, want errTargetChanged", err)
	}
	if after := readAction(t, ctx, pool, id); after.Outcome != before.Outcome {
		t.Fatalf("outcome %q became %q after a refusal that ran nothing",
			before.Outcome, after.Outcome)
	}
}

// An ALTER DATABASE SET shadowed by a role-in-database setting reads back
// not in effect; pg_db_role_setting still holds the forward, so its
// recovery is admitted. Another stored value refuses it.
func TestConfigRecovery_DatabaseSettingBindsToTheStoredValue(t *testing.T) {
	pool, ctx := requireDB(t)
	var db, role string
	if err := pool.QueryRow(ctx, "SELECT current_database(), current_user").
		Scan(&db, &role); err != nil {
		t.Fatalf("current_database: %v", err)
	}
	quoted := `"` + strings.ReplaceAll(db, `"`, `""`) + `"`
	who := `"` + strings.ReplaceAll(role, `"`, `""`) + `"`
	forward := "ALTER DATABASE " + quoted + " SET work_mem = '8MB'"
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, "ALTER ROLE "+who+" IN DATABASE "+quoted+" RESET work_mem")
		_, _ = pool.Exec(bg, "ALTER DATABASE "+quoted+" RESET work_mem")
	})
	if _, err := pool.Exec(ctx, forward); err != nil {
		t.Fatalf("apply: %v", err)
	}
	target, err := configIdentity(ctx, pool, forward)
	if err != nil {
		t.Fatalf("identity: %v", err)
	}
	if _, err := pool.Exec(ctx, "ALTER ROLE "+who+" IN DATABASE "+quoted+
		" SET work_mem = '16MB'"); err != nil {
		t.Fatalf("role override: %v", err)
	}
	if err := checkConfigRecovery(ctx, pool, forward, target); err != nil {
		t.Fatalf("pg_db_role_setting holds the forward; recovery refused: %v", err)
	}
	if _, err := pool.Exec(ctx, "ALTER DATABASE "+quoted+" SET work_mem = '12MB'"); err != nil {
		t.Fatalf("someone else's change: %v", err)
	}
	if err := checkConfigRecovery(ctx, pool, forward, target); !errors.Is(err,
		errTargetChanged) {
		t.Fatalf("another stored value: %v, want errTargetChanged", err)
	}
}

// pendingAutoConf reads the value postgresql.auto.conf holds for name.
func pendingAutoConf(t *testing.T, ctx context.Context, pool *pgxpool.Pool,
	name string) string {
	t.Helper()
	var v string
	if err := pool.QueryRow(ctx, `SELECT setting FROM pg_catalog.pg_file_settings
		WHERE name=$1 AND sourcefile ~ 'postgresql[.]auto[.]conf$'
		ORDER BY seqno DESC LIMIT 1`, name).Scan(&v); err != nil {
		t.Fatalf("read postgresql.auto.conf for %s: %v", name, err)
	}
	return v
}

// The forward is live, and a later, different ALTER SYSTEM value waits for
// a restart. Undoing the forward would discard that pending value, so the
// recovery is refused and postgresql.auto.conf keeps it.
func TestConfigRecovery_LiveForwardWithAnotherPendingValueRefuses(t *testing.T) {
	ctx := context.Background()
	pool := lockAlterSystem(t, ctx, "shared_buffers")
	e := configRecoveryExecutor(pool)
	live := mustSetting(t, ctx, pool, "shared_buffers")
	n, err := strconv.Atoi(live.Setting)
	if err != nil || live.Unit != "8kB" {
		t.Skipf("shared_buffers = %q %q: test needs an 8kB page count", live.Setting,
			live.Unit)
	}
	forward := "ALTER SYSTEM SET shared_buffers = " + live.Setting
	id := applyConfigFinding(t, ctx, e, forward, "ALTER SYSTEM RESET shared_buffers")
	if row := waitOutcome(t, ctx, pool, id); row.Before[attemptKey] == nil {
		t.Fatalf("setup: action = %+v, want attempt-backed", row)
	}
	target, err := configIdentity(ctx, pool, forward)
	if err != nil {
		t.Fatalf("identity: %v", err)
	}
	other := strconv.Itoa(n + 1024)
	if _, err := pool.Exec(ctx, "ALTER SYSTEM SET shared_buffers = "+other); err != nil {
		t.Fatalf("someone else's change: %v", err)
	}
	if _, err := pool.Exec(ctx, "SELECT pg_reload_conf()"); err != nil {
		t.Fatalf("reload: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !mustSetting(t, ctx, pool, "shared_buffers").PendingRestart {
		if time.Now().After(deadline) {
			t.Fatal("setup: the other value is not pending restart")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err := checkConfigRecovery(ctx, pool, forward, target); !errors.Is(err,
		errTargetChanged) {
		t.Fatalf("guard over another pending value = %v, want errTargetChanged", err)
	}
	if err := e.RollbackAction(ctx, id, "operator rollback"); !errors.Is(err,
		errTargetChanged) {
		t.Fatalf("rollback over another pending value = %v, want errTargetChanged", err)
	}
	if got := pendingAutoConf(t, ctx, pool, "shared_buffers"); got != other {
		t.Fatalf("postgresql.auto.conf shared_buffers = %q, want the pending %q", got, other)
	}
}
