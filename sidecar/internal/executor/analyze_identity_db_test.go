package executor

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// A standalone executor still needs a physical cooldown, including a reservation
// while the original executor is collecting its execution counters.
func TestAnalyzeCooldownStandaloneIdentity(t *testing.T) {
	e := &Executor{}
	a := analyzeAdmission{Label: "public.sales"}
	a.Database, a.Relation = 19, 23
	b := a
	b.Database++
	c := a
	c.Relation++
	renamed := a
	renamed.Label = "public.renamed"
	key := e.analyzeKey(a)
	if key != e.analyzeKey(renamed) {
		t.Error("renaming one physical relation escaped its cooldown")
	}
	if !reserveAnalyze(key, 0) {
		t.Fatal("first reservation unavailable")
	}
	defer releaseAnalyze(key)
	if reserveAnalyze(key, 0) {
		t.Fatal("concurrent reservation accepted with cooldown disabled")
	}
	for _, other := range []analyzeAdmission{b, c} {
		k := e.analyzeKey(other)
		if !reserveAnalyze(k, 60) {
			t.Errorf("unrelated database or replacement table is reserved: %+v", other.analyzeTarget)
			continue
		}
		releaseAnalyze(k)
	}
}

func TestAnalyzeCooldownStandaloneCustodian(t *testing.T) {
	for _, pool := range []*pgxpool.Pool{concDB(t), concDB(t)} {
		checkStandaloneCustodian(t, pool)
	}
}

func checkStandaloneCustodian(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := t.Context()
	mustExec(t, pool, ctx, "CREATE TABLE public.paired_sales(id int)")
	p := CustodianProposal{Feature: "maintenance", SQL: "ANALYZE public.paired_sales",
		TargetObjects: []string{"public.paired_sales"}}
	run := func(ctx context.Context) (int64, error) {
		r := custodianRun{executor: concExecutor(t, pool, 500), proposal: p, finding: custodianFinding(p)}
		return r.execute(ctx, ActionPolicyDecision{})
	}
	cancelled, stop := context.WithCancel(ctx)
	stop()
	if id, err := run(cancelled); id != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled execution id=%d err=%v", id, err)
	}
	id, err := run(ctx)
	if err != nil || id <= 0 {
		t.Fatalf("first execution id=%d err=%v", id, err)
	}
	// Rebuild both the connection pool and executor for the repeat.
	pool, err = pgxpool.NewWithConfig(ctx, pool.Config())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	again, err := run(ctx)
	if again != 0 || !errors.Is(err, ErrActionWithheld) ||
		!strings.Contains(err.Error(), "cooldown for 60 minutes") {
		t.Fatalf("replacement executor repeated work id=%d err=%v", again, err)
	}
	var total, bound int
	err = pool.QueryRow(ctx, `SELECT count(*),count(*) FILTER (WHERE
        x.effect_kind='custodian' AND x.state='recorded' AND x.action_id=$1
        AND x.finding_id IS NULL AND x.operation=$2 AND x.settled_at IS NOT NULL
        AND x.pre_state->>'feature'='maintenance'
        AND (x.pre_state->'effect_target'->>'table_oid')::oid=to_regclass($3)
        AND (x.pre_state->'effect_target'->>'database_oid')::oid=
            (SELECT oid FROM pg_database WHERE datname=current_database())
        AND a.sql_executed=$2 AND a.before_state->'analyze_execution'->>'verified'='true')
        FROM sage.execution_attempt x LEFT JOIN sage.action_log a ON a.id=x.action_id`,
		id, p.SQL, p.TargetObjects[0]).Scan(&total, &bound)
	if err != nil || total != 1 || bound != 1 {
		t.Fatalf("expected one durable target receipt, total=%d bound=%d err=%v", total, bound, err)
	}
}

// CREATE STATISTICS issues its own ANALYZE. An abort must never warm the cooldown.
func TestAnalyzeCooldownStatisticsCommitOnly(t *testing.T) {
	fx := newStatsFixture(t)
	fx.exec.WithDatabaseName("stats_scope")
	obj := "public." + fx.table
	fail := errors.New("abort statistics transaction")
	abort := func(o *ddlOpts) { o.after = func(context.Context, pgx.Tx) error { return fail } }
	err := ExecStatistics(fx.ctx, fx.pool, fx.sql, 10*time.Second, abort)
	if !errors.Is(err, fail) || fx.statisticsExist(t) {
		t.Fatalf("late failure did not roll back: %v", err)
	}
	e := concExecutor(t, fx.pool, 500)
	expectAnalyzeAvailable(t, e, obj, true)
	if id, err := fx.run(t, ""); id <= 0 || err != nil || !fx.statisticsBuilt(t) {
		t.Fatalf("create statistics id=%d err=%v", id, err)
	}
	expectAnalyzeAvailable(t, fx.exec, obj, false)
	expectAnalyzeAvailable(t, e, obj, true)
}

func TestAnalyzeCooldownStandaloneStatistics(t *testing.T) {
	pool := concDB(t)
	ctx := t.Context()
	mustExec(t, pool, ctx, "CREATE TABLE public.paired_stats(a int,b int)")
	const sql = "CREATE STATISTICS public.sage_stx_paired_stats_ab (dependencies, ndistinct) " +
		"ON a, b FROM public.paired_stats"
	if err := ExecStatistics(ctx, pool, sql, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	e := concExecutor(t, pool, 500)
	expectAnalyzeAvailable(t, e, "public.paired_stats", false)
	mustExec(t, pool, ctx, "ALTER TABLE public.paired_stats RENAME TO paired_new")
	expectAnalyzeAvailable(t, e, "public.paired_new", false)
	mustExec(t, pool, ctx, "CREATE TABLE public.paired_stats(a int,b int)")
	expectAnalyzeAvailable(t, e, "public.paired_stats", true)
}

func expectAnalyzeAvailable(t *testing.T, e *Executor, obj string, available bool) {
	t.Helper()
	a, err := e.analyzeAdmission(t.Context(), "ANALYZE "+obj, obj, nil)
	if available {
		if err != nil || a.Relation == 0 || a.Database == 0 {
			t.Fatalf("expected live table %s to be available: %+v %v", obj, a, err)
		}
		return
	}
	if !errors.Is(err, errAnalyzeGuard) || !strings.Contains(err.Error(), "cooldown") {
		t.Fatalf("expected cooldown on %s: %v", obj, err)
	}
}

func TestAnalyzeCooldownConcurrentStandaloneTargets(t *testing.T) {
	// Hold each winner's reservation until every competing call has returned.
	// Same relation OIDs on two databases must independently admit one holder.
	const perDatabase = 8
	winners := make(chan string, perDatabase*2)
	ready := make(chan struct{})
	keys := make([]string, 2)
	for i := range keys {
		a := analyzeAdmission{Label: "public.reservations"}
		a.Database, a.Relation = uint32(300+i), 23
		keys[i] = (&Executor{}).analyzeKey(a)
		for range perDatabase {
			go func(key string) {
				<-ready
				if !reserveAnalyze(key, 60) {
					key = ""
				}
				winners <- key
			}(keys[i])
		}
	}
	close(ready)
	counts := map[string]int{}
	for range perDatabase * 2 {
		if k := <-winners; k != "" {
			counts[k]++
			defer releaseAnalyze(k)
		}
	}
	if len(counts) != 2 || counts[keys[0]] != 1 || counts[keys[1]] != 1 {
		t.Fatalf("admitted %v, want exactly one per physical target", counts)
	}
}
