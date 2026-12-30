//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/catalogread"
	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/facts"
	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/optimizer"
	"github.com/pg-sage/sidecar/internal/querystore"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/tuning"
	"github.com/pg-sage/sidecar/internal/verify"
)

// Roadmap 2.2 end to end: a real workload, the tuning agent with a
// scripted model, the real optimizer admission (HypoPG), then the real
// executor pipeline. The index runs through the policy gate like any
// other action and carries the agent's prediction into the outcome
// ledger the calibration reads.

type e2eModel struct{ answers []string }

func (m *e2eModel) ChatWithTools(_ context.Context, _ []llm.Message, _ []llm.ToolSpec,
	_ llm.ToolOptions) (llm.ToolResult, error) {
	if len(m.answers) == 0 {
		return llm.ToolResult{Content: `{"proposals":[]}`, Tokens: 10}, nil
	}
	a := m.answers[0]
	m.answers = m.answers[1:]
	return llm.ToolResult{Content: a, Tokens: 10}, nil
}

func tuningWorkload(t *testing.T, pool *pgxpool.Pool) (int64, *collector.Snapshot,
	*collector.Snapshot) {
	t.Helper()
	mustExec(t, pool, `DROP TABLE IF EXISTS tun_e2e;
		CREATE TABLE tun_e2e (id bigint PRIMARY KEY, customer_id bigint, v text);
		INSERT INTO tun_e2e SELECT g, g % 5000, 'x' FROM generate_series(1, 100000) g;
		ANALYZE tun_e2e;`)
	ctx := context.Background()
	q := "SELECT id, v FROM public.tun_e2e WHERE customer_id = $1"
	for i := 0; i < 40; i++ {
		if _, err := pool.Exec(ctx, q, int64(i)); err != nil {
			t.Fatalf("workload: %v", err)
		}
	}
	var qid, calls int64
	if err := pool.QueryRow(ctx, `SELECT queryid, calls FROM pg_stat_statements
		WHERE dbid=(SELECT oid FROM pg_database WHERE datname=current_database())
		  AND query=$1 ORDER BY calls DESC LIMIT 1`, q).
		Scan(&qid, &calls); err != nil {
		t.Fatalf("pg_stat_statements: %v", err)
	}
	if qid == 0 || calls < 40 {
		t.Fatalf("incomplete workload identity: queryid=%d calls=%d", qid, calls)
	}
	tbl := []collector.TableStats{{SchemaName: "public", RelName: "tun_e2e",
		NLiveTup: 100000, NTupIns: 100000, SeqTupRead: calls * 100000,
		TableBytes: 8 << 20, Relpersistence: "p"}}
	idx := []collector.IndexStats{{SchemaName: "public", RelName: "tun_e2e",
		IndexRelName: "tun_e2e_pkey", IsUnique: true, IsPrimary: true, IsValid: true,
		IndexDef: "CREATE UNIQUE INDEX tun_e2e_pkey ON public.tun_e2e USING btree (id)"}}
	now := time.Now()
	initial := tbl[0]
	initial.SeqTupRead = 10 * 100000
	prev := &collector.Snapshot{CollectedAt: now.Add(-5 * time.Minute),
		Tables:  []collector.TableStats{initial},
		Indexes: idx, Queries: []collector.QueryStats{{QueryID: qid, Query: q, Calls: 10,
			TotalExecTime: 10}}}
	cur := &collector.Snapshot{CollectedAt: now, Tables: tbl, Indexes: idx,
		Queries: []collector.QueryStats{{QueryID: qid, Query: q, Calls: calls,
			TotalExecTime: 5010}}}
	return qid, prev, cur
}

func e2eTuningAgent(t *testing.T, pool *pgxpool.Pool, model tuning.Model,
	at time.Time) *tuning.Agent {
	t.Helper()
	logf := func(level, format string, args ...any) {
		t.Logf("[%s] "+format, append([]any{level}, args...)...)
	}
	var version int
	if err := pool.QueryRow(context.Background(),
		"SELECT current_setting('server_version_num')::int").Scan(&version); err != nil {
		t.Fatalf("version: %v", err)
	}
	cfg := config.DefaultConfig()
	opt := cfg.LLM.Optimizer
	opt.MinSnapshots, opt.MinQueryCalls = 0, 1
	settings := tuning.Settings{Tuning: cfg.Tuning, ConfidenceThreshold: 0.5,
		Memory: cfg.LLM.Optimizer.RejectionMemory, Thresholds: tuning.DefaultThresholds(),
		MaxOutputTokens: 4096, Allowed: map[tuning.ProposalType]bool{
			tuning.ProposeIndexCreate: true, tuning.ProposeStatistics: true}}
	return tuning.New(settings, tuning.Deps{Model: model, Now: func() time.Time { return at },
		Indexes: optimizer.New(pool, &opt, logf), Facts: facts.NewStore(pool),
		Store: tuning.NewPostgresStore(pool, version, catalogread.Default())}, logf)
}

// Each tuning test owns its recommendation, rejection and workload history.
// The agent also returns still-open proposals from the connected database.
func tuningDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), testdb.CreateDatabase(t, "tuning_agent"))
	if err != nil {
		t.Fatal("configure the tuning fixture connection")
	}
	t.Cleanup(pool.Close)
	if err := schema.Bootstrap(t.Context(), pool); err != nil {
		t.Fatalf("bootstrap the tuning database: %v", err)
	}
	mustExec(t, pool, `CREATE EXTENSION IF NOT EXISTS pg_stat_statements;
		CREATE EXTENSION IF NOT EXISTS hypopg`)
	return pool
}

// Simulate a completed day of the same lookup at the measured query ID.
// The hourly history and snapshot counters are simulated. Count every
// inserted row and one full scan per lookup on the unindexed customer ID.
// HypoPG and the executor use the live table.
func seedTuningDay(t *testing.T, pool *pgxpool.Pool, qid int64,
	prev, cur *collector.Snapshot) {
	t.Helper()
	// The optimizer independently prices the latest completed UTC day.
	// Don't begin seeding in the final seconds of its last hour.
	tick := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
	if remaining := time.Until(tick); remaining < 10*time.Second {
		time.Sleep(remaining)
	}
	tag, err := pool.Exec(t.Context(), `WITH covered AS (
		INSERT INTO sage.query_rollup_coverage
			(hour,sampled_exec_ms,sampled_queryids,epoch_breaks,dealloc_delta,snapshots,epoch_source)
		SELECT $2::timestamptz-h*interval '1 hour',60000,1,0,0,4,'recorded'
		FROM generate_series(1,24) h RETURNING hour)
		INSERT INTO sage.query_rollup_hourly
			(queryid,hour,calls,exec_ms,rows,shared_blks_hit,shared_blks_read,
			 temp_blks_read,temp_blks_written,epoch_break,pairs)
		SELECT $1,hour,480,60000,9600,20000,1000,0,0,false,3 FROM covered`,
		qid, time.Now().UTC().Truncate(time.Hour))
	if err != nil || tag.RowsAffected() != 24 {
		t.Fatalf("seed a full day for the workload: hours=%d err=%v", tag.RowsAffected(), err)
	}
	observeTuningDay(t, pool, qid, prev, cur)
}

// Query history alone cannot price maintenance. Include the opening table counters
// before the earliest credited query pair and keep the five-minute regression.
func observeTuningDay(t *testing.T, pool *pgxpool.Pool, qid int64,
	prev, cur *collector.Snapshot) {
	t.Helper()
	base := cur.Tables[0]
	base.SeqTupRead = 0
	var end time.Time
	var scans int64
	err := pool.QueryRow(t.Context(), `SELECT 'public.tun_e2e'::regclass::oid,
		'public.tun_e2e_pkey'::regclass::oid, max(hour) + interval '1 hour', sum(calls)::bigint
		FROM sage.query_rollup_hourly WHERE queryid = $1`, qid).
		Scan(&base.RelID, &cur.Indexes[0].IndexRelID, &end, &scans)
	if err != nil || scans != 24*480 {
		t.Fatalf("read the seeded lookups: %d scans, error %v", scans, err)
	}
	prev.Indexes[0].IndexRelID = cur.Indexes[0].IndexRelID
	cur.CollectedAt = end.UTC()
	prev.CollectedAt = cur.CollectedAt.Add(-5 * time.Minute)
	// The pair ending at the exclusive cutoff belongs to the NEXT hour.
	deltaCalls := cur.Queries[0].Calls - prev.Queries[0].Calls
	prev.Queries[0].Calls, prev.Queries[0].TotalExecTime = scans, 24*60000
	cur.Queries[0].Calls = scans + deltaCalls
	cur.Queries[0].TotalExecTime = prev.Queries[0].TotalExecTime + 500*float64(deltaCalls)
	span := 24*time.Hour + querystore.AnchorLookback
	start := &collector.Snapshot{CollectedAt: cur.CollectedAt.Add(-span),
		Tables: []collector.TableStats{base}, Indexes: cur.Indexes}
	start.System.RelationStatsEpoch = start.CollectedAt
	start.ObserveRelations(nil)
	last := start
	for _, s := range []*collector.Snapshot{prev, cur} {
		s.System.RelationStatsEpoch = start.CollectedAt
		s.Tables[0] = base
		s.Tables[0].SeqScan = s.Queries[0].Calls
		s.Tables[0].SeqTupRead = s.Tables[0].SeqScan * base.NLiveTup
		s.ObserveRelations(last)
		last = s
	}
	delta, _, duration := cur.Tables[0].Activity(0)
	if duration != span || delta.SeqScan != scans+deltaCalls || delta.NTupIns != 0 {
		t.Fatalf("want %d lookups over %v, got %+v over %v", scans+deltaCalls, span, delta, duration)
	}
}

func TestPipelineTuningAgentProposalRunsThroughTheExecutor(t *testing.T) {
	pool := tuningDatabase(t)
	qid, prev, cur := tuningWorkload(t, pool)
	if _, admitted := proposeTuningIndex(t, pool, prev, cur); admitted {
		t.Fatal("the index was admitted without a complete hour of history")
	}
	if _, _, exists := indexAccessMethod(t, pool, "tun_e2e_customer_idx"); exists {
		t.Fatal("the cold tuning proposal built an index")
	}
	seedTuningDay(t, pool, qid, prev, cur)
	f, admitted := proposeTuningIndex(t, pool, prev, cur)
	if !admitted || f.RecommendedSQL == "" ||
		f.Detail["what_if_verdict"] != optimizer.WhatIfVerified {
		t.Fatalf("admitted=%t verdict=%v", admitted, f.Detail["what_if_verdict"])
	}
	executeTuningIndex(t, pool, f, qid)
}

func proposeTuningIndex(t *testing.T, pool *pgxpool.Pool,
	prev, cur *collector.Snapshot) (analyzer.Finding, bool) {
	t.Helper()
	model := &e2eModel{answers: []string{`{"proposals":[{"type":` +
		`"index_create","ddl":"CREATE INDEX CONCURRENTLY tun_e2e_customer_idx ON ` +
		`public.tun_e2e (customer_id)","evidence":["S1"],"expected_change_pct":-50}]}`}}
	agent := e2eTuningAgent(t, pool, model, cur.CollectedAt)
	out, err := agent.Tune(context.Background(), cur, prev)
	if err != nil {
		t.Fatalf("tune: %v", err)
	}
	if len(model.answers) != 0 {
		t.Fatal("the tuning agent never requested the scripted proposal")
	}
	for _, cand := range out.Findings {
		if cand.Category == optimizer.OptimizerCategory &&
			analyzer.OptimizerFindingTable(cand) == "public.tun_e2e" &&
			cand.Detail["producer"] == tuning.Producer {
			return cand, true
		}
	}
	return analyzer.Finding{}, false
}

func executeTuningIndex(t *testing.T, pool *pgxpool.Pool, f analyzer.Finding, qid int64) {
	t.Helper()
	cfg := autonomousConfig()
	cfg.Verify.IOCapacity = &config.IOCapacityConfig{ReadWriteMBps: 1000, WALMBps: 1000}
	an, ex := newPipelineExecutor(t, pool, cfg)
	monitor := verify.NewIOMonitor(pool, "e2e", 14*24*time.Hour)
	ctx := context.Background()
	if err := monitor.Sample(ctx); err != nil {
		t.Fatalf("prime IO sampler: %v", err)
	}
	time.Sleep(1100 * time.Millisecond)
	if err := monitor.Sample(ctx); err != nil {
		t.Fatalf("sample IO rate: %v", err)
	}
	ex.WithIOEvidence(monitor)
	driveFinding(t, pool, an, ex, f)
	act, ok := latestActionFor(t, pool, f.Category, f.ObjectIdentifier)
	if !ok || !isExecutedOutcome(act.Outcome) {
		t.Fatalf("the agent's verified index runs through the executor: %+v %v", act, ok)
	}
	if _, valid, exists := indexAccessMethod(t, pool, "tun_e2e_customer_idx"); !exists || !valid {
		t.Fatal("index tun_e2e_customer_idx was not built")
	}
	var source, method, targets string
	if err := pool.QueryRow(ctx, `SELECT predicted->>'source', prediction_method,
		predicted->>'target_queryids' FROM sage.action_outcome WHERE action_log_id = $1`,
		act.ID).Scan(&source, &method, &targets); err != nil {
		t.Fatalf("outcome ledger: %v", err)
	}
	if source != tuning.PredictionSource || method != verify.MethodHypoPG ||
		targets != fmt.Sprintf("[%d]", qid) {
		t.Fatalf("predicted = source %q method %q targets %s", source, method, targets)
	}
}
