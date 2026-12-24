package executor

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/config"
)

// Run a real persisted recommendation and standing gate in an isolated database.
// The fake dispatcher only observes events, never sends an external message.
type cycleFailure struct {
	pool     *pgxpool.Pool
	exec     *Executor
	finding  int64
	events   mockDispatcher
	failures []string
}

const cycleAnalyze = "ANALYZE public.rc_failure"

func newCycleFailure(t *testing.T, dispatch bool) *cycleFailure {
	t.Helper()
	ctx, pool := t.Context(), concDB(t)
	fx := &cycleFailure{pool: pool}
	mustExec(t, pool, ctx, "CREATE TABLE public.rc_failure(id int)")
	f := analyzer.Finding{Category: "stale_statistics", Severity: "warning", ObjectType: "table",
		ObjectIdentifier: "public.rc_failure", Title: "cycle failure", RecommendedSQL: cycleAnalyze,
		ActionRisk: "safe"}
	err := pool.QueryRow(ctx, `INSERT INTO sage.findings
        (category, severity, object_type, object_identifier, title, detail, recommendation,
         recommended_sql) VALUES ($1,$2,$3,$4,$5,'{}','rec',$6) RETURNING id`,
		f.Category, f.Severity, f.ObjectType, f.ObjectIdentifier, f.Title, cycleAnalyze).Scan(&fx.finding)
	if err != nil {
		t.Fatal(err)
	}
	proposeDurable(t, pool, []analyzer.Finding{f})
	cfg := config.DefaultConfig()
	cfg.Trust.Level = "autonomous"
	cfg.Trust.Tier3Safe = true
	cfg.Trust.MaintenanceWindow = "always"
	cfg.Safety.LockTimeoutMs = 300
	log := func(_ string, msg string, args ...any) {
		if strings.HasPrefix(msg, "execution failed for ") {
			fx.failures = append(fx.failures, fmt.Sprintf(msg, args...))
		}
	}
	fx.exec = withTestStandingGate(New(pool, cfg, time.Now().Add(-90*24*time.Hour), log))
	if dispatch {
		fx.exec.WithDispatcher(&fx.events)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := fx.exec.Shutdown(ctx); err != nil {
			t.Errorf("executor shutdown: %v", err)
		}
	})
	return fx
}

// A missing table used to be an execution failure fixture. Once it disappears,
// maintenance admission should withhold it before a claim or attempt exists.
func TestRunCycleMissingAnalyzeTargetBlockedBeforeClaim(t *testing.T) {
	fx := newCycleFailure(t, true)
	ctx := t.Context()
	mustExec(t, fx.pool, ctx, "DROP TABLE public.rc_failure")
	fx.exec.RunCycle(ctx, false)
	var reason, detail, verdict string
	err := fx.pool.QueryRow(ctx, `SELECT verdict,reason,
        COALESCE(evidence->'maintenance_privilege'->>'detail','')
        FROM sage.decision ORDER BY id DESC LIMIT 1`).Scan(&verdict, &reason, &detail)
	if err != nil || verdict != "blocked" || reason != reasonCapabilityUnverified ||
		!strings.Contains(detail, "check one existing schema-qualified table") {
		t.Fatalf("missing target verdict=%s reason=%s detail=%s err=%v", verdict, reason, detail, err)
	}
	var untouched bool
	err = fx.pool.QueryRow(ctx, `SELECT status='open' AND acted_on_at IS NULL
        AND NOT EXISTS(SELECT FROM sage.action_log WHERE finding_id=$1)
        AND NOT EXISTS(SELECT FROM sage.execution_attempt WHERE finding_id=$1)
        FROM sage.findings WHERE id=$1`, fx.finding).Scan(&untouched)
	if err != nil || !untouched || len(fx.failures) != 0 || len(fx.events.events) != 0 {
		t.Fatalf("untouched=%v err=%v failed logs=%v events=%d",
			untouched, err, fx.failures, len(fx.events.events))
	}
	t.Logf("stored refusal %s/%s, %s", verdict, reason, detail)
}

func (fx *cycleFailure) runAgainstLock(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	defer holdLock(t, ctx, fx.pool, "public.rc_failure", "SHARE UPDATE EXCLUSIVE")()
	fx.exec.RunCycle(ctx, false)
	if len(fx.failures) != 1 ||
		!strings.Contains(fx.failures[0], `execution failed for "cycle failure"`) ||
		!strings.Contains(fx.failures[0], "SQLSTATE 55P03") ||
		!strings.Contains(fx.failures[0], "lock timeout") {
		t.Fatalf("want one SQL lock failure, got %v", fx.failures)
	}
	var attempts, failed, actions int
	err := fx.pool.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE
     x.state='failed' AND x.settled_at IS NOT NULL AND x.operation=$2
     AND a.outcome='failed' AND a.sql_executed=$2 AND a.decision_id=x.decision_id
     AND d.verdict='execute' AND v.verdict='failed' AND v.reason LIKE '%55P03%'
     AND f.status='open' AND f.acted_on_at IS NULL),
     (SELECT count(*) FROM sage.action_log WHERE finding_id=$1)
     FROM sage.execution_attempt x
     LEFT JOIN sage.action_log a ON a.id=x.action_id AND a.finding_id=x.finding_id
     LEFT JOIN sage.decision d ON d.id=a.decision_id
     LEFT JOIN sage.verification v ON v.id=a.verification_id AND v.action_log_id=a.id
     LEFT JOIN sage.findings f ON f.id=x.finding_id
     WHERE x.finding_id=$1`, fx.finding, cycleAnalyze).Scan(&attempts, &failed, &actions)
	if err != nil || attempts != 1 || failed != 1 || actions != 1 {
		t.Fatalf("lock failure attempts=%d failed=%d actions=%d err=%v", attempts, failed, actions, err)
	}
}

// A real table admits the action before the conflicting lock rejects ANALYZE.
func TestCoverage_RunCycle_ExecFailure(t *testing.T) {
	fx := newCycleFailure(t, false)
	fx.runAgainstLock(t)
}

func TestCoverage_RunCycle_ExecFailureWithDispatcher(t *testing.T) {
	fx := newCycleFailure(t, true)
	fx.runAgainstLock(t)
	if len(fx.events.events) != 1 {
		t.Fatalf("expected exactly one failure notification: %v", fx.events.events)
	}
	evt := fx.events.events[0]
	reason, _ := evt.Data["error"].(string)
	if evt.Type != "action_failed" || evt.Severity != "warning" || evt.Data["sql"] != cycleAnalyze ||
		evt.Subject != "Action failed: cycle failure" || !strings.Contains(reason, "SQLSTATE 55P03") ||
		!strings.Contains(reason, "lock timeout") || !strings.Contains(evt.Body, reason) {
		t.Fatalf("expected actionable lock timeout notification: %+v", evt)
	}
}
