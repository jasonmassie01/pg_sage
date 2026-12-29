package schema

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const recoveryStep = "ddlUpgradeRecoveryNotice"

func insertRecoveryNotice(t *testing.T, pool *pgxpool.Pool,
	category string, closing, retired, allowed bool) {
	t.Helper()
	const sql = `INSERT INTO sage.subscription_notice
        (database_name, category, object_identifier, finding_id, finding_created_at,
         title, severity, closing, retired, attempt, accepted_channels)
        VALUES ('orders', $1, 'U4', 7, now(), 'Check', 'warning', $2, $3, 3, ARRAY[9])`
	tag, err := pool.Exec(t.Context(), sql, category, closing, retired)
	if allowed {
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("expected %q closing=%t retired=%t to persist: %v",
				category, closing, retired, err)
		}
		return
	}
	var failure *pgconn.PgError
	if !errors.As(err, &failure) || failure.Code != "23514" {
		t.Fatalf("expected check rejection for %q closing=%t retired=%t, got %v",
			category, closing, retired, err)
	}
}

// CHECK-04. A clean bootstrap and a second boot keep ordinary recoveries,
// retirement closures and both legacy subscription categories distinct.
func TestUpgradeRecoveryNoticeFresh(t *testing.T) {
	pool := freshSchemaPool(t, "upgrade_recovery_new")
	insertRecoveryNotice(t, pool, "upgrade_readiness", true, false, true)
	insertRecoveryNotice(t, pool, "upgrade_readiness", true, true, true)
	insertRecoveryNotice(t, pool, "subscription_errors", false, false, true)
	insertRecoveryNotice(t, pool, "subscription_lag", true, false, true)
	insertRecoveryNotice(t, pool, "upgrade_readiness", false, false, false)
	insertRecoveryNotice(t, pool, "upgrade_readiness", false, true, false)
	insertRecoveryNotice(t, pool, "subscription_lag", false, true, false)
	insertRecoveryNotice(t, pool, "unknown", true, false, false)
	insertRecoveryNotice(t, pool, "", true, true, false)
	if ledgerRows(t, pool)[recoveryStep] == "" {
		t.Fatal("missing upgrade recovery migration receipt")
	}
}

func priorNoticeSteps(t *testing.T) []migrationStep {
	t.Helper()
	steps := migrationSteps()
	for i, s := range steps {
		if s.name == "ddlUpgradeRetirementNotice" {
			return steps[:i+1]
		}
	}
	t.Fatal("missing prior retirement migration")
	return nil
}

// CHECK-05. Use the exact historical SQL for the prior catalog. A catalog
// recheck can run the old migration again even after a successful upgrade.
func TestUpgradeRecoveryNoticeHistory(t *testing.T) {
	ctx, pool := t.Context(), newPool(t, "upgrade_recovery_history")
	if _, err := pool.Exec(ctx, fullSchemaDDL); err != nil {
		t.Fatal(err)
	}
	previous := priorNoticeSteps(t)
	ledger := withMigrationLedger(ctx, &migrationLedger{})
	if _, err := runMigrationSteps(ledger, pool, previous); err != nil {
		t.Fatalf("stage retirement-only catalog: %v", err)
	}
	insertRecoveryNotice(t, pool, "upgrade_readiness", true, true, true)
	insertRecoveryNotice(t, pool, "subscription_errors", false, false, true)
	insertRecoveryNotice(t, pool, "upgrade_readiness", true, false, false)
	if err := Bootstrap(ctx, pool); err != nil {
		t.Fatalf("upgrade previous catalog: %v", err)
	}
	insertRecoveryNotice(t, pool, "upgrade_readiness", true, false, true)
	if _, err := pool.Exec(ctx, ddlUpgradeRetirementNotice); err != nil {
		t.Fatalf("prior migration failed on upgraded schema: %v", err)
	}
	if err := Bootstrap(ctx, pool); err != nil {
		t.Fatalf("restart: %v", err)
	}
	insertRecoveryNotice(t, pool, "upgrade_readiness", true, false, true)
	insertRecoveryNotice(t, pool, "upgrade_readiness", false, false, false)
	const q = `SELECT count(*), count(*) FILTER (WHERE retired),
        count(*) FILTER (WHERE NOT closing), count(*) FILTER (WHERE closing AND NOT retired)
        FROM sage.subscription_notice WHERE accepted_channels=ARRAY[9] AND attempt=3`
	var total, retired, openings, recovered int
	err := pool.QueryRow(ctx, q).Scan(&total, &retired, &openings, &recovered)
	if err != nil || total != 4 || retired != 1 || openings != 1 || recovered != 2 {
		t.Fatalf("lost queue state: total %d, retired %d, open %d, recovered %d: %v",
			total, retired, openings, recovered, err)
	}
}

func blockedNoticeMigration(t *testing.T, pool *pgxpool.Pool, sql string, complete bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "LOCK TABLE sage.subscription_notice IN ACCESS SHARE MODE"); err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(ctx, sql)
	if complete {
		if err != nil {
			t.Fatalf("completed migration tried to replace the constraint again: %v", err)
		}
		return
	}
	var failure *pgconn.PgError
	if !errors.As(err, &failure) || failure.Code != sqlLockNotAvailable {
		t.Fatalf("expected bounded lock failure, got %v", err)
	}
}

// CHECK-06. A failed lock must leave the old rule in force. A retry
// through the migration runner can then advance the catalog exactly once.
func TestUpgradeRecoveryNoticeLockRetry(t *testing.T) {
	ctx, pool := t.Context(), newPool(t, "upgrade_recovery_retry")
	for _, sql := range []string{"CREATE SCHEMA sage", ddlSubscriptionNotice,
		ddlUpgradeRetirementNotice} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	steps := migrationSteps()
	at := len(priorNoticeSteps(t))
	if at >= len(steps) || steps[at].name != recoveryStep {
		t.Fatal("recovery migration must follow retirement")
	}
	sql := steps[at].sql
	blockedNoticeMigration(t, pool, sql, false)
	insertRecoveryNotice(t, pool, "upgrade_readiness", true, false, false)
	if _, err := runMigrationStep(ctx, pool, steps[at]); err != nil {
		t.Fatalf("apply recovery migration after contention: %v", err)
	}
	insertRecoveryNotice(t, pool, "upgrade_readiness", true, false, true)
	blockedNoticeMigration(t, pool, sql, true)
	insertRecoveryNotice(t, pool, "upgrade_readiness", false, false, false)
}
