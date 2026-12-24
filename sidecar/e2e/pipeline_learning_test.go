//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/testdb"
)

func positiveCount(s string) bool {
	n, err := strconv.Atoi(s)
	return err == nil && n > 0
}

// During the first week the policy gate asks first. Once the learning
// period has elapsed, the same index still has no measured IO baseline.
// A policy decision only authorizes an attempt. Require the later load
// decision, current catalog and complete action history to agree.
func checkForeignKeyAdmission(pool *pgxpool.Pool) (bool, string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var indexes, writes, findings, withheld int
	err := pool.QueryRow(ctx, `WITH child AS (
		SELECT id FROM sage.findings
		WHERE category='missing_fk_index' AND object_identifier LIKE '%pipe_child%'
	) SELECT
		(SELECT count(*) FROM pg_index i
		 JOIN pg_attribute a ON a.attrelid=i.indrelid AND a.attnum=i.indkey[0]
		 WHERE i.indrelid='public.pipe_child'::regclass AND a.attname='parent_id'),
		(SELECT count(*) FROM sage.action_log
		 WHERE action_type IN ('create_index','create_index_concurrently')
		   AND (finding_id IN (SELECT id FROM child) OR sql_executed LIKE '%pipe_child%')),
		(SELECT count(*) FROM child),
		(SELECT count(*) FROM sage.admission_withheld w
		 JOIN child c ON w.finding_key='finding:'||c.id
		 JOIN sage.decision d ON d.id=w.decision_id
		 WHERE w.database_name=current_database() AND w.occurrences>0
		   AND w.reason IN ('load_unavailable','learning_baseline')
		   AND d.evidence->'load_admission'->>'ok'='false'
		   AND d.evidence->'load_admission'->>'reason'=w.reason)`).
		Scan(&indexes, &writes, &findings, &withheld)
	if err != nil {
		return false, fmt.Sprintf("read final FK index and load decision: %v", err)
	}
	return indexes == 0 && writes == 0 && findings == 1 && withheld > 0,
		fmt.Sprintf("fk_indexes=%d creates=%d findings=%d withheld=%d",
			indexes, writes, findings, withheld)
}

// Before a synthetic elapsed interval is used, require the real binary
// to claim the isolated database with explicit Act and a fresh learning week.
func requirePipelinePermission(t *testing.T, run *pipelineRun) string {
	t.Helper()
	var name string
	err := run.pool.QueryRow(t.Context(), `SELECT database_name FROM sage.permission
		WHERE level='act' AND source='file' AND learning_started_at > now()-interval '1 day'`,
	).Scan(&name)
	if err != nil || name == "" || name != run.pool.Config().ConnConfig.Database {
		t.Fatalf("explicit Act did not bind a new permission to the scenario database: %v", err)
	}
	return name
}

// A fresh cluster must explicitly tell the operator it is learning. A
// developer may be running against a long-lived disposable cluster, where
// the 24-hour and 10-minute windows can legitimately have passed.
func checkLearningReceipts(t *testing.T, run *pipelineRun, db string) {
	t.Helper()
	var recentTables, recentQueries bool
	err := run.pool.QueryRow(t.Context(), `SELECT
		greatest(pg_postmaster_start_time(),d.stats_reset) > now()-interval '24 hours',
		greatest(pg_postmaster_start_time(),s.stats_reset) > now()-interval '10 minutes'
		FROM pg_stat_database d CROSS JOIN pg_stat_statements_info s
		WHERE d.datname=current_database()`).Scan(&recentTables, &recentQueries)
	if err != nil {
		t.Fatalf("inspect the fixture's statistics epochs: %v", err)
	}
	for category, cold := range map[string]bool{
		"table_bloat": recentTables, "autovacuum_tuning": recentTables, "slow_query": recentQueries,
	} {
		if !cold {
			t.Logf("the fixture has an established statistics epoch for %s", category)
			continue
		}
		assertColdDetector(t, run, db, category)
	}
}

func assertColdDetector(t *testing.T, run *pipelineRun, db, category string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		var learning, absent bool
		err := run.pool.QueryRow(ctx, `SELECT EXISTS (
			SELECT FROM sage.review_producer_receipt WHERE database_name=$1 AND category=$2
				AND state='failed' AND reason='learning'),
			NOT EXISTS (SELECT FROM sage.findings WHERE category=$2 AND status='open')`,
			db, category).Scan(&learning, &absent)
		if err != nil {
			t.Fatalf("inspect %s learning receipt: %v", category, err)
		}
		if learning || !absent {
			run.report.add(t, "CHECK-COLD-"+category, learning && absent,
				"cold detector records learning and withholds the finding")
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("the binary never recorded learning for %s", category)
		case <-ticker.C:
		}
	}
}

// Mature-interval fixture. Only the evidence horizon is simulated. Every
// counter, relation ID, statement and elapsed interval comes from PostgreSQL.
// The sidecar process continues to enforce its own permission and policy.
// OutOfCycle enters the same derivation, persistence and recommendation path
// as a normal analysis without waiting a day for the new cluster to age.
func publishMatureEvidence(t *testing.T, run *pipelineRun, db, path string,
	opts pipelineRunOptions) {
	t.Helper()
	cfg, err := config.Load([]string{"--config", path})
	if err != nil {
		t.Fatal("cannot load pipeline fixture configuration")
	}
	coll := collectPipelineInterval(t, run.pool, cfg)
	current, previous := coll.SnapshotPair()
	observed := evaluatePipelineRules(t, current, previous, cfg)
	logf := func(string, string, ...any) {}
	a := analyzer.New(run.pool, cfg, coll, nil, nil, nil, nil, logf)
	a.WithDatabaseName(db)
	if opts.tier3Safe && !opts.degraded {
		// During week one this measured change still needs a human.
		publishPipelineFindings(t, a, observed["pipe_week"])
		week := []seededObject{{"A05", "pipe_week"}, {"A02", "pipe_child"}}
		awaitSeedVerdicts(t, run, "CHECK-WEEK", week,
			policy.VerdictQueueApproval, policy.ReasonApprovalRequired)
		// The child may receive routine ANALYZE from day one. Check just
		// its index in A02, and the table setting independently here.
		assertNoActionsOn(t, run, "CHECK-WEEK-NO-ALTER", week[:1])
	}
	// Move only the fixture permission's start time past the week. The
	// fresh proposal below targets a different table from the pending one.
	tag, err := run.pool.Exec(t.Context(), `UPDATE sage.permission
		SET learning_started_at=now()-interval '8 days'
		WHERE database_name=$1 AND level='act' AND source='file'`, db)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("advance the isolated permission week: rows=%d err=%v", tag.RowsAffected(), err)
	}
	publishPipelineFindings(t, a, observed["pipe_bloat"], observed["pipe_av"], observed["pg_sleep"])
}

func publishPipelineFindings(t *testing.T, a *analyzer.Analyzer, findings ...analyzer.Finding) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	err := a.RunOutOfCycle(ctx, func(context.Context) (analyzer.OutOfCycle, bool, error) {
		// Only the seeded objects were sampled. No unobserved object should resolve.
		return analyzer.OutOfCycle{Findings: findings, Incomplete: []string{
			"table_bloat", "autovacuum_tuning", "slow_query",
		}}, true, nil
	})
	if err != nil {
		t.Fatalf("publish measured findings to the sidecar: %v", err)
	}
}

// Statistics belong to the writing backend until it publishes them.
// Reading the updates from a second session or sleeping cannot force that.
func publishPipelineWrites(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	writer, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the pipeline writer: %v", err)
	}
	defer writer.Release()
	// Even three reports on PostgreSQL 14 stay below the vacuum threshold.
	const updates = `UPDATE pipe_av SET n=n+1 WHERE id<=200;
		UPDATE pipe_week SET n=n+1 WHERE id<=200`
	if _, err := writer.Exec(ctx, updates); err != nil {
		t.Fatalf("update the pipeline tables: %v", err)
	}
	const visible = `SELECT count(*)=2 FROM pg_stat_user_tables
		WHERE schemaname='public' AND relname IN ('pipe_av','pipe_week') AND n_dead_tup>0`
	if err := testdb.ReportStats(ctx, writer, visible, updates); err != nil {
		t.Fatalf("publish dead tuple counts before the second sample: %v", err)
	}
}

// Force collection on both sides of actual writes and slow statements.
// The hourly interval prevents an unrelated timer sample splitting the pair.
func collectPipelineInterval(t *testing.T, pool *pgxpool.Pool,
	cfg *config.Config) *collector.Collector {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	var version int
	if err := pool.QueryRow(ctx, "SELECT current_setting('server_version_num')::int").Scan(
		&version); err != nil {
		cancel()
		t.Fatal("read PostgreSQL version for the sampling interval")
	}
	if err := testdb.FlushIdleSessions(ctx, pool); err != nil {
		cancel()
		t.Fatalf("publish initial pipeline counts before sampling: %v", err)
	}
	cfg.Collector.IntervalSeconds = 3600
	coll := collector.New(pool, cfg, version, func(string, string, ...any) {})
	done := make(chan struct{})
	go func() { defer close(done); coll.Run(ctx) }()
	defer func() { cancel(); <-done }()
	if err := coll.CheckAgain(ctx); err != nil {
		t.Fatalf("collect the initial pipeline sample: %v", err)
	}
	publishPipelineWrites(t, ctx, pool)
	for i := 0; i < 4; i++ {
		mustExec(t, pool, "SELECT pg_sleep(0.6)")
	}
	if err := coll.CheckAgain(ctx); err != nil {
		t.Fatalf("collect the second pipeline sample: %v", err)
	}
	return coll
}

func evaluatePipelineRules(t *testing.T, current, previous *collector.Snapshot,
	cfg *config.Config) map[string]analyzer.Finding {
	t.Helper()
	if current == nil || previous == nil || !current.CollectedAt.After(previous.CollectedAt) ||
		current.System.RelationStatsEpoch.IsZero() || current.StatsEpoch.IsZero() ||
		!current.System.RelationStatsEpoch.Equal(previous.System.RelationStatsEpoch) ||
		!current.StatsEpoch.Equal(previous.StatsEpoch) {
		t.Fatal("need two complete pipeline samples from the same statistics epoch")
	}
	now, before := *current, *previous
	// The copies represent the same observations after the learning horizon.
	epoch := before.CollectedAt.Add(-25 * time.Hour)
	now.System.RelationStatsEpoch, before.System.RelationStatsEpoch = epoch, epoch
	now.StatsEpoch, before.StatsEpoch = epoch, epoch
	out := make(map[string]analyzer.Finding)
	for _, rule := range analyzer.AllRules {
		switch rule.Name {
		case "table_bloat", "autovacuum_tuning", "slow_queries":
			for _, f := range rule.Fn(&now, &before, cfg, nil) {
				if name := pipelineTarget(f); name != "" {
					out[name] = f
				}
			}
		}
	}
	for _, wanted := range []string{"pipe_bloat", "pipe_av", "pipe_week", "pg_sleep"} {
		if _, ok := out[wanted]; !ok {
			t.Fatalf("measured pipeline snapshots did not produce a finding for %s", wanted)
		}
	}
	return out
}

func pipelineTarget(f analyzer.Finding) string {
	switch f.Category {
	case "table_bloat":
		if f.ObjectIdentifier == "public.pipe_bloat" {
			return "pipe_bloat"
		}
	case "autovacuum_tuning":
		switch f.ObjectIdentifier {
		case "public.pipe_av", "public.pipe_week":
			return strings.TrimPrefix(f.ObjectIdentifier, "public.")
		}
	case "slow_query":
		if strings.Contains(fmt.Sprint(f.Detail["query"]), "pg_sleep") {
			return "pg_sleep"
		}
	}
	return ""
}
