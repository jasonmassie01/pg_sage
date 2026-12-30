package tuning

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/facts"
	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/optimizer"
	"github.com/pg-sage/sidecar/internal/querystore"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/verify"
)

// The agent end to end on real PostgreSQL: a real workload in
// pg_stat_statements, the real optimizer admission with real HypoPG, the
// real rejection memory and the real stores. Only the model is scripted.

type realWorkload struct {
	schema  string
	queryID int64
	prev    *collector.Snapshot
	cur     *collector.Snapshot
}

func requireHypoPG(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		"CREATE EXTENSION IF NOT EXISTS hypopg"); err != nil {
		t.Fatalf("HypoPG is part of the test server image: %v", err)
	}
}

// ordersWorkload creates s.orders with 100k rows and runs a selective
// lookup on customer_id, then reads it back from pg_stat_statements.
func ordersWorkload(t *testing.T, pool *pgxpool.Pool) realWorkload {
	t.Helper()
	ctx := context.Background()
	s := freshSchema(t, pool)
	mustExec(t, pool, "CREATE TABLE "+s+".orders (id bigint PRIMARY KEY, customer_id bigint, "+
		"status text, created_at timestamptz)")
	mustExec(t, pool, "INSERT INTO "+s+".orders SELECT g, g % 5000, "+
		"(ARRAY['open','paid','shipped'])[g % 3 + 1], now() - g * interval '1 minute' "+
		"FROM generate_series(1, 100000) g")
	mustExec(t, pool, "ANALYZE "+s+".orders")
	q := "SELECT id, status FROM " + s + ".orders WHERE customer_id = $1"
	var w realWorkload
	w.schema = s
	w.queryID = workloadQueryID(t, pool, q)
	// Other packages' tests reset pg_stat_statements on the shared test
	// server: run the workload again until it is read back whole.
	calls, err := int64(0), error(nil)
	for attempt := 0; attempt < 5 && calls < 40; attempt++ {
		runOrdersWorkload(t, pool, q)
		err = pool.QueryRow(ctx, `SELECT sum(calls)::bigint FROM pg_stat_statements
			WHERE queryid = $1 AND dbid = (SELECT oid FROM pg_database
			WHERE datname = current_database())`, w.queryID).Scan(&calls)
	}
	if err != nil || calls < 40 {
		t.Fatalf("pg_stat_statements must track the workload: %d calls, %v", calls, err)
	}
	tbl := collector.TableStats{SchemaName: s, RelName: "orders", NLiveTup: 100000,
		TableBytes: 8 << 20, Relpersistence: "p"}
	idx := []collector.IndexStats{{SchemaName: s, RelName: "orders",
		IndexRelName: "orders_pkey", IsUnique: true, IsPrimary: true, IsValid: true,
		IndexDef: "CREATE UNIQUE INDEX orders_pkey ON " + s + ".orders USING btree (id)"}}
	// The interval: all but the first 10 calls, with enough time to be a case.
	w.prev = snapAt(t0, []collector.QueryStats{{QueryID: w.queryID, Query: q, Calls: 10,
		TotalExecTime: 10}}, []collector.TableStats{tbl}, idx)
	w.cur = snapAt(t0.Add(5*time.Minute), []collector.QueryStats{{QueryID: w.queryID,
		Query: q, Calls: calls, TotalExecTime: 10 + 5000}}, []collector.TableStats{tbl}, idx)
	seedOrdersHours(t, pool, w)
	return w
}

// workloadQueryID reads the statement's query identifier from EXPLAIN.
// Matching pg_stat_statements by query text is not enough: PostgreSQL 18
// jumbles relation names, so the same lookup on an earlier test's schema
// shares the queryid and keeps that schema's text.
func workloadQueryID(t *testing.T, pool *pgxpool.Pool, q string) int64 {
	t.Helper()
	var raw []byte
	if err := pool.QueryRow(context.Background(), "EXPLAIN (VERBOSE, FORMAT JSON) "+q,
		int64(1)).Scan(&raw); err != nil {
		t.Fatalf("explain the workload: %v", err)
	}
	var plans []struct {
		QueryID int64 `json:"Query Identifier"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 ||
		plans[0].QueryID == 0 {
		t.Fatalf("query identifier from EXPLAIN (%v): %s", err, raw)
	}
	return plans[0].QueryID
}

func runOrdersWorkload(t *testing.T, pool *pgxpool.Pool, q string) {
	t.Helper()
	for i := 0; i < 40; i++ {
		if _, err := pool.Exec(context.Background(), q, int64(i)); err != nil {
			t.Fatalf("workload: %v", err)
		}
	}
}

func realOptimizer(t *testing.T, pool *pgxpool.Pool) *optimizer.Optimizer {
	t.Helper()
	cfg := config.DefaultConfig().LLM.Optimizer
	cfg.MinSnapshots = 0
	cfg.MinQueryCalls = 1
	return optimizer.New(pool, &cfg, noLog)
}

func realAgent(t *testing.T, pool *pgxpool.Pool, model Model,
	opt *optimizer.Optimizer) (*Agent, *logSink) {
	t.Helper()
	logs := &logSink{}
	return New(defaultSettings(), Deps{Model: model, Indexes: opt,
		Facts: facts.NewStore(pool), Store: pgStore(t, pool),
		Now: func() time.Time { return t0 }}, logs.fn), logs
}

// Keep the five-minute query regression inside the day seeded by seedOrdersHours.
// Model one scan per lookup after the load, including the first rollup's lookback.
func dailyOrdersWorkload(t *testing.T, pool *pgxpool.Pool) realWorkload {
	t.Helper()
	w := ordersWorkload(t, pool)
	base := w.prev.Tables[0]
	base.NTupIns = base.NLiveTup
	var end time.Time
	var scans int64
	err := pool.QueryRow(t.Context(), `SELECT to_regclass($1)::oid, to_regclass($2)::oid,
		max(hour) + interval '1 hour', sum(calls)::bigint
		FROM sage.query_rollup_hourly WHERE queryid = $3`,
		w.schema+".orders", w.schema+".orders_pkey", w.queryID).
		Scan(&base.RelID, &w.prev.Indexes[0].IndexRelID, &end, &scans)
	if err != nil || scans != 24*480 {
		t.Fatalf("read orders identities and daily lookups: %d scans, %v", scans, err)
	}
	w.cur.Indexes[0].IndexRelID = w.prev.Indexes[0].IndexRelID
	w.cur.CollectedAt = end.UTC()
	w.prev.CollectedAt = w.cur.CollectedAt.Add(-5 * time.Minute)
	span := 24*time.Hour + querystore.AnchorLookback
	start := snapAt(w.cur.CollectedAt.Add(-span), nil, []collector.TableStats{base}, w.prev.Indexes)
	start.System.RelationStatsEpoch = start.CollectedAt
	start.ObserveRelations(nil)
	prev := start
	for _, s := range []*collector.Snapshot{w.prev, w.cur} {
		s.System.RelationStatsEpoch = start.CollectedAt
		s.Tables[0] = base
		s.Tables[0].SeqScan = scans - (w.cur.Queries[0].Calls - s.Queries[0].Calls)
		s.Tables[0].SeqTupRead = s.Tables[0].SeqScan * base.NLiveTup
		s.ObserveRelations(prev)
		prev = s
	}
	delta, _, elapsed := w.cur.Tables[0].Activity(0)
	if elapsed != span || delta.SeqScan != scans || delta.NTupIns != 0 {
		t.Fatalf("expected %d scans since setup over %v, got %v: %+v", scans, span, elapsed, delta)
	}
	return w
}

func (w realWorkload) indexAgent(t *testing.T, pool *pgxpool.Pool, model Model,
	opt *optimizer.Optimizer) (*Agent, *logSink) {
	t.Helper()
	a, logs := realAgent(t, pool, model, opt)
	a.deps.Now = func() time.Time { return w.cur.CollectedAt }
	return a, logs
}

// Replay the same proposal without the opening reading. The last five minutes
// alone cannot verify an index or justify remembering a rejection.
func (w realWorkload) shortOrderCase(t *testing.T, pool *pgxpool.Pool,
	model *scriptedModel) (analyzer.TuningOutput, *logSink) {
	t.Helper()
	copySample := func(s *collector.Snapshot) *collector.Snapshot {
		out := snapAt(s.CollectedAt, s.Queries, []collector.TableStats{s.Tables[0]}, s.Indexes)
		out.System.RelationStatsEpoch = s.System.RelationStatsEpoch
		return out
	}
	prev, cur := copySample(w.prev), copySample(w.cur)
	prev.ObserveRelations(nil)
	cur.ObserveRelations(prev)
	if _, _, elapsed := cur.Tables[0].Activity(0); elapsed != 5*time.Minute {
		t.Fatalf("expected five minutes of table observations, got %v", elapsed)
	}
	replay := &scriptedModel{turns: model.turns}
	agent, logs := w.indexAgent(t, pool, replay, realOptimizer(t, pool))
	out, err := agent.Tune(t.Context(), cur, prev)
	if err != nil {
		t.Fatalf("tune without opening counters: %v", err)
	}
	var rows int
	err = pool.QueryRow(t.Context(), `SELECT count(*) FROM sage.optimizer_rejection
		WHERE schema_name = $1`, w.schema).Scan(&rows)
	if err != nil || rows != 0 {
		t.Fatalf("missing opening counters: rejection memory rows = %d, %v", rows, err)
	}
	return out, logs
}

func TestAgentRealDB_VerifiedIndexWithRealHypoPG(t *testing.T) {
	pool := tuningHistoryDB(t)
	w := dailyOrdersWorkload(t, pool)
	model := &scriptedModel{turns: []func([]llm.Message) (llm.ToolResult, error){
		toolCall("explain", fmt.Sprintf(`{"queryid":%d}`, w.queryID)),
		answer(fmt.Sprintf(`{"proposals":[{"type":"index_create","ddl":"CREATE INDEX `+
			`CONCURRENTLY orders_customer_idx ON %s.orders (customer_id)",`+
			`"evidence":["S1","R1"],"expected_change_pct":-50}]}`, w.schema))}}
	short, _ := w.shortOrderCase(t, pool, model)
	held, ok := findingByCategory(short.Findings, optimizer.OptimizerCategory)
	cost, _ := held.Detail["worth"].(*optimizer.Worth)
	if !ok || held.Detail["what_if_verdict"] != optimizer.WhatIfUnverified ||
		held.Detail["what_if_measured"] != 1 || held.Detail["hypopg_validated"] != false ||
		cost == nil || cost.HoursSeen != 24 || cost.WriteMsPerDay != -1 {
		t.Fatalf("expected measured plan with unknown writes, got %+v, worth %+v", held, cost)
	}
	agent, logs := w.indexAgent(t, pool, model, realOptimizer(t, pool))
	out, err := agent.Tune(context.Background(), w.cur, w.prev)
	if err != nil {
		t.Fatalf("tune: %v", err)
	}
	f, ok := findingByCategory(out.Findings, optimizer.OptimizerCategory)
	if !ok {
		t.Fatalf("findings = %+v logs %v", out.Findings, logs.lines)
	}
	cost, _ = f.Detail["worth"].(*optimizer.Worth)
	if f.Detail["what_if_verdict"] != optimizer.WhatIfVerified ||
		f.Detail["what_if_measured"] != 1 || f.Detail["hypopg_validated"] != true ||
		cost == nil || cost.HoursSeen != 24 || cost.WriteMsPerDay != 0 {
		t.Fatalf("HypoPG measured the index: %v", f.Detail)
	}
	pe, _ := f.Detail["predicted_effect"].(map[string]any)
	expected, _ := pe["expected_change_pct"].(float64)
	if pe["method"] != verify.MethodHypoPG || expected > -10 {
		t.Fatalf("predicted effect = %v", pe)
	}
	if !strings.Contains(f.RecommendedSQL, "CONCURRENTLY") || f.RollbackSQL == "" {
		t.Fatalf("finding = %+v", f)
	}
	// The explain tool really planned the statement on this server; a
	// parameterized statement has a plan only on PostgreSQL 16+ (generic).
	toolMsg := model.msgs[1][len(model.msgs[1])-1].Content
	if serverVersion(t, pool) >= 160000 && !strings.Contains(toolMsg, "orders") {
		t.Fatalf("explain result = %q", toolMsg)
	}
	if serverVersion(t, pool) < 160000 && !strings.Contains(toolMsg, PlanSourceNone) {
		t.Fatalf("before PG16 the parameterized statement has no plan: %q", toolMsg)
	}
}

func TestAgentRealDB_RejectedIdeaIsRememberedAndNotRemeasured(t *testing.T) {
	pool := tuningHistoryDB(t)
	w := dailyOrdersWorkload(t, pool)
	useless := fmt.Sprintf(`{"proposals":[{"type":"index_create","ddl":"CREATE INDEX `+
		`CONCURRENTLY orders_created_idx ON %s.orders (created_at)","evidence":["S1"],`+
		`"expected_change_pct":-30},{"type":"create_statistics","table":"%s.orders",`+
		`"columns":["customer_id","status"],"kinds":["dependencies"],"evidence":["S1"],`+
		`"expected_change_pct":-20}]}`, w.schema, w.schema)
	model := &scriptedModel{turns: []func([]llm.Message) (llm.ToolResult, error){
		answer(useless), answer(useless)}}
	_, shortLogs := w.shortOrderCase(t, pool, model)
	if !shortLogs.contains(string(ReasonWhatIfRejected)) {
		t.Fatalf("expected a measured rejection without memory: %v", shortLogs.lines)
	}
	opt := realOptimizer(t, pool)
	agent, logs := w.indexAgent(t, pool, model, opt)
	if _, err := agent.Tune(context.Background(), w.cur, w.prev); err != nil {
		t.Fatalf("cycle 1: %v", err)
	}
	if !logs.contains(string(ReasonWhatIfRejected)) {
		t.Fatalf("cycle 1 measures and rejects the index: %v", logs.lines)
	}
	var rows int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM
		sage.optimizer_rejection WHERE schema_name = $1`, w.schema).Scan(&rows); err != nil ||
		rows != 1 {
		t.Fatalf("rejection memory rows = %d %v", rows, err)
	}
	out, err := agent.Tune(context.Background(), w.cur, w.prev)
	if err != nil {
		t.Fatalf("cycle 2: %v", err)
	}
	if !logs.contains(string(ReasonAlreadyMeasured)) || opt.MemoryStats().WhatIfSkipped != 1 {
		t.Fatalf("cycle 2 does not re-measure: skips %d logs %v",
			opt.MemoryStats().WhatIfSkipped, logs.lines)
	}
	if _, ok := findingByCategory(out.Findings, CategoryStatistics); !ok {
		t.Fatalf("the statistics proposal is still admitted: %+v", out.Findings)
	}
}

func TestAgentRealDB_ConfirmedFactFromTheRealStore(t *testing.T) {
	pool := tuningHistoryDB(t)
	w := ordersWorkload(t, pool)
	store := facts.NewStore(pool)
	_, err := store.Declare(context.Background(), facts.Proposal{
		Type: facts.TypeAppMigrations, Kind: facts.KindTable, Subject: w.schema + ".orders",
		Source: facts.SourceOperator, ProposedBy: "test",
		Evidence:  []facts.Citation{{Kind: "operator", Ref: "test", ObservedAt: time.Now()}},
		Rationale: "the app's migrations own it"}, "alice@example.com", "")
	if err != nil {
		t.Fatalf("declare: %v", err)
	}
	model := &scriptedModel{turns: []func([]llm.Message) (llm.ToolResult, error){
		answer(fmt.Sprintf(`{"proposals":[{"type":"index_create","ddl":"CREATE INDEX `+
			`CONCURRENTLY orders_customer_idx ON %s.orders (customer_id)",`+
			`"evidence":["S1"],"expected_change_pct":-50}]}`, w.schema))}}
	agent, _ := realAgent(t, pool, model, realOptimizer(t, pool))
	out, err := agent.Tune(context.Background(), w.cur, w.prev)
	if err != nil {
		t.Fatalf("tune: %v", err)
	}
	f, ok := findingByCategory(out.Findings, optimizer.OptimizerCategory)
	if !ok || f.RecommendedSQL != "" || f.Detail["source_fix"] == nil {
		t.Fatalf("finding = %+v", f)
	}
	if !strings.Contains(model.msgs[0][1].Content, "operator-confirmed") {
		t.Fatal("the confirmed fact is in the packet")
	}
}

func tuningHistoryDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), testdb.CreateDatabase(t, "agent_history"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err = schema.Bootstrap(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	requireHypoPG(t, pool)
	return pool
}

// Keep the real statement identifier and supply 24 complete buckets so
// the agent can compare daily savings with the cost of maintaining an index.
func seedOrdersHours(t *testing.T, pool *pgxpool.Pool, w realWorkload) {
	t.Helper()
	w.cur.System.RelationStatsEpoch = w.cur.CollectedAt.Add(-24 * time.Hour)
	w.prev.System.RelationStatsEpoch = w.cur.System.RelationStatsEpoch
	tag, err := pool.Exec(t.Context(), `WITH history AS (
        INSERT INTO sage.query_rollup_coverage
            (hour,sampled_exec_ms,sampled_queryids,epoch_breaks,
             dealloc_delta,snapshots,epoch_source)
        SELECT date_trunc('hour',now(),'UTC')-h*interval '1 hour',60000,1,0,0,4,'recorded'
        FROM generate_series(1,24) h RETURNING hour)
        INSERT INTO sage.query_rollup_hourly
        (queryid,hour,calls,exec_ms,rows,shared_blks_hit,shared_blks_read,
         temp_blks_read,temp_blks_written,epoch_break,pairs)
        SELECT $1,hour,480,60000,9600,20000,1000,0,0,false,3 FROM history`, w.queryID)
	if err != nil || tag.RowsAffected() != 24 {
		t.Fatalf("order history: %v %v", tag, err)
	}
}
