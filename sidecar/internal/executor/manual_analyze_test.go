package executor

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/config"
)

func TestExecuteManualAnalyzeUsesDedicatedAnalyzePath(t *testing.T) {
	pool, ctx := requireDB(t)
	_ = SetEmergencyStop(ctx, pool, false, "test")

	const tableName = "public.test_manual_analyze_path"
	_, _ = pool.Exec(ctx, `DROP TABLE IF EXISTS public.test_manual_analyze_path`)
	_, err := pool.Exec(ctx,
		`CREATE TABLE public.test_manual_analyze_path (id int)`)
	if err != nil {
		t.Fatalf("create table: %v", err)
	}
	_, err = pool.Exec(ctx,
		`INSERT INTO public.test_manual_analyze_path (id) VALUES (1), (2)`)
	if err != nil {
		t.Fatalf("insert rows: %v", err)
	}
	t.Cleanup(func() {
		cctx := context.Background()
		_, _ = pool.Exec(cctx,
			"DELETE FROM sage.action_log WHERE sql_executed = $1",
			"ANALYZE public.test_manual_analyze_path")
		_, _ = pool.Exec(cctx,
			"DELETE FROM sage.findings WHERE object_identifier = $1",
			tableName)
		_, _ = pool.Exec(cctx,
			`DROP TABLE IF EXISTS public.test_manual_analyze_path`)
	})

	var findingID int
	err = pool.QueryRow(ctx,
		`INSERT INTO sage.findings
		 (category, severity, object_type, object_identifier,
		  title, detail, recommendation, recommended_sql)
		 VALUES ('stale_statistics', 'warning', 'table', $1,
		         'manual analyze stale stats', '{}', 'run analyze',
		         'ANALYZE public.test_manual_analyze_path')
		 RETURNING id`,
		tableName,
	).Scan(&findingID)
	if err != nil {
		t.Fatalf("insert finding: %v", err)
	}

	e := &Executor{
		pool: pool,
		cfg: &config.Config{
			Trust: config.TrustConfig{Level: "advisory"},
			Safety: config.SafetyConfig{
				DDLTimeoutSeconds: 10,
				LockTimeoutMs:     5000,
			},
			Tuner: config.TunerConfig{
				AnalyzeCooldownMinutes: 30,
				AnalyzeTimeoutMs:       10000,
			},
		},
		recentActions: make(map[string]time.Time),
		logFn:         func(string, string, ...any) {},
		shutdownCh:    make(chan struct{}),
	}

	withTestStandingGate(e)
	actionID, err := e.ExecuteManual(
		ctx, findingID, "ANALYZE public.test_manual_analyze_path", "", nil)
	if err != nil {
		t.Fatalf("ExecuteManual analyze: %v", err)
	}
	if actionID <= 0 {
		t.Fatalf("actionID=%d, want > 0", actionID)
	}
	_, err = e.analyzeAdmission(ctx, "ANALYZE "+tableName, tableName, nil)
	if !errors.Is(err, errAnalyzeGuard) || !strings.Contains(err.Error(), "cooldown for 30 minutes") {
		t.Fatalf("manual analyze repeat should be in cooldown: %v", err)
	}
}
