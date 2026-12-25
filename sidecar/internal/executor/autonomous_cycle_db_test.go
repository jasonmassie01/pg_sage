package executor

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/config"
)

// A cycle spends the real rolling performance budget. Actions from earlier
// tests in the shared database can park a proposal before it reaches Apply.
func isolatedCycleFinding(t *testing.T, f analyzer.Finding) (
	*pgxpool.Pool, context.Context, int64,
) {
	t.Helper()
	pool, ctx := isolatedSageDB(t)
	var spent bool
	err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM sage.action_log)
        OR EXISTS (SELECT FROM sage.decision WHERE verdict = 'execute')`).Scan(&spent)
	if err != nil || spent {
		t.Fatalf("expected a fresh policy window, spent=%t err=%v", spent, err)
	}
	if err := SetEmergencyStop(ctx, pool, false, "test"); err != nil {
		t.Fatalf("prepare cycle: %v", err)
	}
	if _, err := pool.Exec(ctx, "CREATE TABLE public.rc_target(id int, val text)"); err != nil {
		t.Fatalf("create cycle target: %v", err)
	}
	var id int64
	err = pool.QueryRow(ctx, `INSERT INTO sage.findings
        (category, severity, object_type, object_identifier, title, detail,
         recommendation, recommended_sql)
        VALUES ($1, $2, $3, $4, $5, $6, 'rec', $7) RETURNING id`,
		f.Category, f.Severity, f.ObjectType, f.ObjectIdentifier, f.Title, f.Detail,
		f.RecommendedSQL).Scan(&id)
	if err != nil {
		t.Fatalf("seed cycle finding: %v", err)
	}
	proposeDurable(t, pool, []analyzer.Finding{f})
	return pool, ctx, id
}

func observeCycle(t *testing.T, ctx context.Context, pool *pgxpool.Pool,
	cfg *config.Config, prefix string) {
	t.Helper()
	var seen atomic.Bool
	e := New(pool, cfg, time.Now().Add(-40*24*time.Hour), func(_, msg string, args ...any) {
		if strings.HasPrefix(fmt.Sprintf(msg, args...), prefix) {
			seen.Store(true)
		}
	})
	withTestStandingGate(e)
	e.RunCycle(ctx, false)
	drain, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := e.Shutdown(drain); err != nil {
		t.Fatalf("drain cycle monitors: %v", err)
	}
	if !seen.Load() {
		var verdict, reason string
		err := pool.QueryRow(ctx, `SELECT verdict, reason FROM sage.decision
            ORDER BY id DESC LIMIT 1`).Scan(&verdict, &reason)
		t.Fatalf("expected %q log, latest decision %q / %q, err %v", prefix, verdict, reason, err)
	}
}

func TestCoverage_RunCycle_AutoExecTransaction(t *testing.T) {
	verifyCycleReloption(t, "0.15", "")
}

func TestCoverage_RunCycle_WithRollbackSQL(t *testing.T) {
	verifyCycleReloption(t, "0.2",
		"ALTER TABLE public.rc_target RESET (autovacuum_vacuum_scale_factor)")
}

func verifyCycleReloption(t *testing.T, value, undo string) {
	t.Helper()
	cfg := cycleCooldownConfig()
	cfg.Trust.RollbackCooldownDays = 0
	sql := "ALTER TABLE public.rc_target SET (autovacuum_vacuum_scale_factor = 0.15)"
	if undo != "" {
		cfg.Trust.RollbackThresholdPct = 10
		cfg.Trust.RollbackWindowMinutes = 1
		sql = "ALTER TABLE public.rc_target SET (autovacuum_vacuum_scale_factor=0.2)"
	}
	f := analyzer.Finding{
		Category: "rc_auto_exec_cat", Severity: "warning", ObjectType: "table",
		ObjectIdentifier: "public.rc_target", Title: "auto exec test", Detail: map[string]any{},
		RecommendedSQL: sql, RollbackSQL: undo, ActionRisk: "safe",
	}
	pool, ctx, id := isolatedCycleFinding(t, f)
	observeCycle(t, ctx, pool, cfg, `executed "auto exec test"`)
	opts := reloptions(t, ctx, pool, f.ObjectIdentifier)
	if len(opts) != 1 || opts[0] != "autovacuum_vacuum_scale_factor="+value {
		t.Fatalf("expected committed scale factor %s, got %v", value, opts)
	}
	var recorded bool
	err := pool.QueryRow(ctx, `SELECT count(*) = 1 AND bool_and(
        f.acted_on_at IS NOT NULL AND f.action_log_id = a.id AND a.sql_executed = $2
        AND ($3::boolean OR (position('RESET' in a.rollback_sql)>0
            AND position('autovacuum_vacuum_scale_factor' in a.rollback_sql)>0)))
        FROM sage.findings f JOIN sage.action_log a ON a.finding_id=f.id
        WHERE f.id = $1`, id, sql, undo == "").Scan(&recorded)
	if err != nil || !recorded {
		t.Fatalf("missing action, finding link or inverse, recorded=%t err=%v", recorded, err)
	}
}

func TestCoverage_RunCycle_HysteresisBlocks(t *testing.T) {
	f := analyzer.Finding{
		Category: "rc_hyst_cat", Severity: "warning", ObjectType: "index",
		ObjectIdentifier: "public.rc_target", Title: "hysteresis test",
		Detail:         map[string]any{"what_if_verdict": "verified"},
		RecommendedSQL: "CREATE INDEX CONCURRENTLY idx_rc_hyst ON public.rc_target (id)",
		ActionRisk:     "safe",
	}
	pool, ctx, id := isolatedCycleFinding(t, f)
	_, err := pool.Exec(ctx, `INSERT INTO sage.action_log
        (action_type, finding_id, sql_executed, outcome, executed_at)
        VALUES ('create_index', $1, $2, 'rolled_back', now())`, id, f.RecommendedSQL)
	if err != nil {
		t.Fatalf("seed rolled-back action: %v", err)
	}
	cfg := cycleCooldownConfig()
	cfg.Trust.RollbackCooldownDays = 30
	observeCycle(t, ctx, pool, cfg, `skipping "hysteresis test" — rolled back recently (cooldown)`)
	var held bool
	err = pool.QueryRow(ctx, `SELECT to_regclass('public.idx_rc_hyst') IS NULL
        AND count(*) = 1 AND bool_and(outcome = 'rolled_back')
        FROM sage.action_log WHERE finding_id = $1`, id).Scan(&held)
	if err != nil || !held {
		t.Fatalf("cooldown did not preserve only the original rollback, held=%t err=%v", held, err)
	}
}
