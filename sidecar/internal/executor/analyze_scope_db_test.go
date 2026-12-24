package executor

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/analyzer"
)

func scopedAnalyzeJob(t *testing.T, pool *pgxpool.Pool, member string) analyzeJob {
	t.Helper()
	obj := "public.analyze_scope_orders"
	sql := "ANALYZE " + obj
	var id int
	err := pool.QueryRow(t.Context(), `INSERT INTO sage.findings
		(category, severity, object_type, object_identifier, title, detail,
		  recommendation, recommended_sql)
		VALUES ('stale_statistics','warning','table',$1,'refresh','{}','check',$2)
		RETURNING id`, obj, sql).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	e := withTestStandingGate(manualExecutor(pool))
	e.WithDatabaseName(member)
	return analyzeJob{pool, e, id, obj, sql}
}

func TestAnalyzeProofCooldownSeparatesDatabases(t *testing.T) {
	ctx := t.Context()
	first, second := concDB(t), concDB(t)
	for _, p := range []*pgxpool.Pool{first, second} {
		mustExec(t, p, ctx, "CREATE TABLE public.analyze_scope_orders (a int,b int)")
	}
	firstJob := scopedAnalyzeJob(t, first, "blue")
	secondJob := scopedAnalyzeJob(t, second, "green")
	for _, j := range []analyzeJob{firstJob, secondJob} {
		j.load(t, 10001)
		id, err := j.manual(ctx)
		if err != nil || id <= 0 {
			t.Fatalf("independent job on %s blocked, id=%d err=%v", j.exec.databaseName, id, err)
		}
	}
	repeat := scopedAnalyzeJob(t, second, "green")
	id, err := repeat.manual(ctx)
	if id != 0 || err == nil || !strings.Contains(err.Error(), "cooldown") {
		t.Fatalf("same member and target should still cool down, id=%d err=%v", id, err)
	}
}

func TestAnalyzeProofRejectsPartialAndMultipleTargets(t *testing.T) {
	j := newAnalyzeJob(t)
	ctx := t.Context()
	mustExec(t, j.pool, ctx, "CREATE TABLE "+j.obj+"_child () INHERITS ("+j.obj+")")
	t.Cleanup(func() {
		_, _ = j.pool.Exec(context.Background(), "DROP TABLE IF EXISTS "+j.obj+"_child")
	})
	for _, sql := range []string{"ANALYZE " + j.obj, "ANALYZE " + j.obj + ", " + j.obj + "_child"} {
		j.sql = sql
		j.update(t, sql, "{}")
		id, err := j.manual(ctx)
		if id != 0 || !errors.Is(err, ErrActionWithheld) {
			t.Fatalf("ambiguous work admitted, id=%d err=%v", id, err)
		}
		j.untouched(t)
	}
}

func TestAnalyzeProofCycleRunsOnSingleLeaf(t *testing.T) {
	p := concDB(t)
	ctx := t.Context()
	mustExec(t, p, ctx, `CREATE TABLE public.partition_root (a int, b int)
		PARTITION BY RANGE (a);
		CREATE TABLE public.analyze_scope_orders PARTITION OF public.partition_root
		FOR VALUES FROM (0) TO (20000)`)
	j := scopedAnalyzeJob(t, p, "leaf")
	j.load(t, 10001)
	f := analyzer.Finding{
		Category: "stale_statistics", ObjectIdentifier: j.obj, ActionRisk: "safe",
		RecommendedSQL: j.sql, Title: "stale leaf", Detail: map[string]any{"size_mb": float64(0)},
	}
	e := ceilingExecutor(p, 2000)
	e.WithDatabaseName("leaf")
	id, err := e.Apply(ctx, e.findingIntent(f, int64(j.id), false, nil))
	if err != nil || id <= 0 {
		t.Fatalf("authorized cycle returned %d %v", id, err)
	}
	requireAnalyzeProof(t, p, id, j.obj)
}

func TestAnalyzeProofStatementControlsRouting(t *testing.T) {
	for _, sql := range []string{`ANALYZE "public"."vacuum Queue";`,
		`ANALYZE "public"."reindex warnings";`} {
		if got := categorizeAction(sql); got != "analyze" {
			t.Fatalf("classified a quoted identifier as the action, got %q", got)
		}
	}
}
