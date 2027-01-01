package analyzer

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/optimizer"
	"github.com/pg-sage/sidecar/internal/querystore"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// Integration (indexes-12): an analyzer with no tuning agent (llm off)
// and the index floor proposes one HypoPG-verified missing_index for a
// seq-scan workload on orders(customer_id), persists it once across
// cycles, and never re-proposes a shape the agent left open.

func floorPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, testdb.CreateDatabase(t, "analyzer_floor"))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := schema.Bootstrap(ctx, pool); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if err := schema.MigrateConfigSchema(ctx, pool); err != nil {
		t.Fatalf("migrate rollup tables: %v", err)
	}
	setup := `CREATE TABLE public.orders (id bigserial PRIMARY KEY, customer_id int NOT NULL,
			total numeric NOT NULL);
		INSERT INTO public.orders (customer_id, total)
			SELECT g % 5000, g FROM generate_series(1, 50000) g;
		ANALYZE public.orders`
	if _, err := pool.Exec(ctx, setup); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	if _, err := pool.Exec(ctx, "CREATE EXTENSION hypopg"); err != nil {
		t.Skipf("HypoPG server extension unavailable on this image: %v", err)
	}
	return pool
}

// Feed a full day of measured queries. HypoPG by itself only prices a
// plan, not how often that plan runs or the extra cost of updating it.
func floorHistory(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	_, err := pool.Exec(t.Context(), `INSERT INTO sage.query_rollup_coverage
		(hour,sampled_exec_ms,sampled_queryids,epoch_breaks,dealloc_delta,snapshots,epoch_source)
		SELECT date_trunc('hour',now(),'UTC')-h*interval '1 hour',5400,1,0,0,4,'recorded'
		FROM generate_series(1,24) h;
		INSERT INTO sage.query_rollup_hourly(queryid,hour,calls,exec_ms,rows,shared_blks_hit,
		 shared_blks_read,temp_blks_read,temp_blks_written,epoch_break,pairs)
		SELECT 11,hour,900,5400,9000,20000,1000,0,0,false,3
		FROM sage.query_rollup_coverage`)
	if err != nil {
		t.Fatal(err)
	}
}

func floorCycleSnap(t *testing.T, pool *pgxpool.Pool) *collector.Snapshot {
	t.Helper()
	end := time.Now().UTC().Truncate(time.Hour)
	snap := &collector.Snapshot{
		CollectedAt: end, System: collector.SystemStats{RelationStatsEpoch: end.Add(-48 * time.Hour)},
		Tables: []collector.TableStats{{SchemaName: "public", RelName: "orders",
			NLiveTup: 50000, SeqScan: 21600, SeqTupRead: 21600 * 50000, NTupIns: 50000}},
		Indexes: []collector.IndexStats{{SchemaName: "public", RelName: "orders",
			IndexRelName: "orders_pkey", IsUnique: true, IsPrimary: true, IsValid: true,
			IndexDef: "CREATE UNIQUE INDEX orders_pkey ON public.orders USING btree (id)"}},
		Queries: []collector.QueryStats{{QueryID: 11, Calls: 21600, MeanExecTime: 6,
			TotalExecTime: 129600, Query: "SELECT id, total FROM orders WHERE customer_id = $1"}},
	}
	err := pool.QueryRow(t.Context(), `SELECT 'public.orders'::regclass::oid,
		'public.orders_pkey'::regclass::oid`).Scan(&snap.Tables[0].RelID, &snap.Indexes[0].IndexRelID)
	if err != nil {
		t.Fatalf("read orders and primary key identities: %v", err)
	}
	return snap
}

// Model a read-only day after the initial load. The first query rollup can
// include a pair that started before the first credited hour.
func measuredFloorSnap(t *testing.T, pool *pgxpool.Pool) *collector.Snapshot {
	t.Helper()
	snap := floorCycleSnap(t, pool)
	span := 24*time.Hour + querystore.AnchorLookback
	start := &collector.Snapshot{
		CollectedAt: snap.CollectedAt.Add(-span), System: snap.System,
		Tables: []collector.TableStats{snap.Tables[0]}, Indexes: snap.Indexes,
	}
	start.Tables[0].SeqScan, start.Tables[0].SeqTupRead = 0, 0
	start.ObserveRelations(nil)
	snap.ObserveRelations(start)
	delta, _, elapsed := snap.Tables[0].Activity(0)
	if elapsed != span || delta.SeqScan != 21600 || delta.NTupIns != 0 {
		t.Fatalf("expected only modeled scans over %v, got %v: %+v", span, elapsed, delta)
	}
	return snap
}

func floorCycleAnalyzer(pool *pgxpool.Pool) *Analyzer {
	cfg := config.DefaultConfig()
	cfg.LLM.Optimizer.MinSnapshots = 0
	cfg.LLM.Optimizer.MinQueryCalls = 1
	logFn := func(string, string, ...any) {}
	a := New(pool, cfg, nil, nil, nil, nil, nil, logFn)
	a.WithIndexFloor(optimizer.NewFloor(optimizer.New(pool, &cfg.LLM.Optimizer, logFn),
		logFn))
	return a
}

func floorCycle(t *testing.T, a *Analyzer, snap *collector.Snapshot) []Finding {
	t.Helper()
	a.eval = newCycleEval()
	a.eval.seqHeavy = []string{"public.orders"}
	return a.runProducers(context.Background(), snap, nil)
}

func openRows(t *testing.T, pool *pgxpool.Pool, ident string) (int, string) {
	t.Helper()
	var n int
	var src string
	err := pool.QueryRow(context.Background(), `SELECT count(*),
		COALESCE(max(detail->>'source'), '') FROM sage.findings
		WHERE category = 'missing_index' AND object_identifier = $1 AND status = 'open'`,
		ident).Scan(&n, &src)
	if err != nil {
		t.Fatalf("read findings: %v", err)
	}
	return n, src
}

func TestIndexFloorDB_NoLLMRuntimeProposesTheVerifiedIndexOnce(t *testing.T) {
	pool := floorPool(t)
	a := floorCycleAnalyzer(pool)
	ctx := context.Background()
	if got := floorCycle(t, a, measuredFloorSnap(t, pool)); len(got) != 0 {
		t.Fatalf("approved on hypothetical cost without history: %v", got)
	}
	floorHistory(t, pool)
	held := floorCycle(t, a, floorCycleSnap(t, pool))
	if len(held) != 1 || held[0].ObjectIdentifier != customerID {
		t.Fatalf("missing opening counters: expected the customer index for review, got %+v", held)
	}
	d := held[0].Detail
	w, _ := d["worth"].(*optimizer.Worth)
	if d["what_if_verdict"] != optimizer.WhatIfUnverified || d["hypopg_validated"] != false ||
		d["what_if_measured"] != 1 || w == nil || w.HoursSeen != 24 || w.WriteMsPerDay != -1 {
		t.Fatalf("query history alone must leave write cost unknown: %+v, worth %+v", d, w)
	}
	for cycle := 1; cycle <= 2; cycle++ {
		out := floorCycle(t, a, measuredFloorSnap(t, pool))
		if len(out) != 1 || out[0].ObjectIdentifier != customerID {
			t.Fatalf("cycle %d: findings = %+v", cycle, out)
		}
		f := out[0]
		w, _ := f.Detail["worth"].(*optimizer.Worth)
		if w == nil || w.HoursSeen != 24 || w.WriteMsPerDay != 0 {
			t.Fatalf("cycle %d: expected a measured read-only day, got %+v", cycle, w)
		}
		if f.Detail["source"] != optimizer.FloorSource ||
			f.Detail["what_if_verdict"] != optimizer.WhatIfVerified ||
			f.Detail["what_if_measured"] != 1 || f.Detail["hypopg_validated"] != true ||
			f.RecommendedSQL == "" || f.RollbackSQL == "" {
			t.Fatalf("cycle %d: finding = %+v", cycle, f)
		}
		if err := UpsertFindings(ctx, pool, out); err != nil {
			t.Fatalf("cycle %d: upsert: %v", cycle, err)
		}
		if n, src := openRows(t, pool, customerID); n != 1 || src != optimizer.FloorSource {
			t.Fatalf("cycle %d: open rows %d source %q", cycle, n, src)
		}
	}
	if !a.eval.resolvable(nil)["missing_index"] {
		t.Fatal("a complete floor run judges its own findings")
	}
}

func TestIndexFloorDB_AgentShapeIsNotProposedAgain(t *testing.T) {
	pool := floorPool(t)
	floorHistory(t, pool)
	agent := Finding{Category: "missing_index", Severity: "info", ObjectType: "index",
		ObjectIdentifier: customerID, Title: "Index recommendation for public.orders",
		Detail:         map[string]any{"producer": "tuning_agent", "table": "public.orders"},
		Recommendation: "the agent's", RecommendedSQL: "CREATE INDEX CONCURRENTLY " +
			"orders_customer_idx ON public.orders (customer_id)"}
	if err := UpsertFindings(context.Background(), pool, []Finding{agent}); err != nil {
		t.Fatalf("seed the agent finding: %v", err)
	}
	a := floorCycleAnalyzer(pool)
	if out := floorCycle(t, a, measuredFloorSnap(t, pool)); len(out) != 0 {
		t.Fatalf("the floor re-proposed the agent's open shape: %+v", out)
	}
	if !a.eval.kept("missing_index")[customerID] {
		t.Fatal("the agent's open finding must not resolve on a floor cycle")
	}
	if n, src := openRows(t, pool, customerID); n != 1 || src != "" {
		t.Fatalf("open rows %d source %q, want the agent's alone", n, src)
	}
}
