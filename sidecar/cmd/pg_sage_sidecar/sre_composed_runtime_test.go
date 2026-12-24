package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/notify"
	"github.com/pg-sage/sidecar/internal/rca"
	"github.com/pg-sage/sidecar/internal/sre/probes"
)

// The two fleet members must share the production dispatcher registry.
// These isolated databases hold only unsealed synthetic webhook rules.
func composedDispatcher(t *testing.T, c *config.Config, control *pgxpool.Pool) *notify.Dispatcher {
	t.Helper()
	d := sharedDispatcherFor(control, func() (*config.Config, *notify.PoolStore) {
		return c, notify.NewPoolStore(control, nil)
	})
	t.Cleanup(func() {
		notifyDispatchersMu.Lock()
		defer notifyDispatchersMu.Unlock()
		delete(notifyDispatchers, control)
		delete(notifyStores, control)
	})
	return d
}

// composedRuntime is one monitored database's wiring.
type composedRuntime struct {
	name    string
	cfg     *config.Config
	pool    *pgxpool.Pool
	coll    *collector.Collector
	adapter *rcaAdapter
	eng     *rca.Engine
	workers sync.WaitGroup
}

func startComposedRuntime(
	t *testing.T, ctx context.Context, c *config.Config, name string,
	pool, control *pgxpool.Pool, llmClient *llm.Client,
) *composedRuntime {
	t.Helper()
	var version int
	err := pool.QueryRow(ctx, "SELECT current_setting('server_version_num')::int").Scan(&version)
	if err != nil {
		t.Fatalf("%s: server version: %v", name, err)
	}
	rt := &composedRuntime{name: name, pool: pool, cfg: c}
	rt.coll = collector.New(pool, c, version, func(string, string, ...any) {})
	rt.eng = rca.NewEngine(&c.RCA, func(string, string, ...any) {})
	rt.eng.WithDispatcher(composedDispatcher(t, c, control))
	ctx, cancel := context.WithCancel(ctx)
	t.Cleanup(func() {
		cancel()
		rt.workers.Wait()
	})
	rt.workers.Go(func() { rt.coll.Run(ctx) })
	if llmClient != nil {
		rt.eng.WithLLM(llmClient)
	}
	rt.adapter = newRCAAdapter(rcaAdapterDeps{ctx: ctx, eng: rt.eng, pool: pool,
		name: name, cfg: c, logFn: func(string, string, ...any) {},
		workers: &rt.workers,
		probes:  probes.NewRunner(pool, probes.Catalog(), sreProbeLimiter)})
	for deadline := time.Now().Add(15 * time.Second); rt.coll.LatestSnapshot() == nil; {
		if time.Now().After(deadline) {
			t.Fatalf("%s: collector produced no snapshot", name)
		}
		time.Sleep(50 * time.Millisecond)
	}
	return rt
}

// slowCycle is one analyzer cycle with no lock-chain findings.
func (rt *composedRuntime) slowCycle(t *testing.T, ctx context.Context) {
	t.Helper()
	rt.adapter.Analyze(rt.coll.LatestSnapshot(), rt.coll.PreviousSnapshot(),
		rt.cfg, nil)
	if err := rt.adapter.PersistIncidents(ctx, rt.pool); err != nil {
		t.Fatalf("%s persist: %v", rt.name, err)
	}
}

func (rt *composedRuntime) fastTick(t *testing.T, ctx context.Context) {
	t.Helper()
	if rt.adapter.fastPath == nil {
		t.Fatalf("%s: lock-chain fast path was not started", rt.name)
	}
	if err := rt.adapter.fastPath.Tick(ctx); err != nil {
		t.Fatalf("%s fast tick: %v", rt.name, err)
	}
}

func (rt *composedRuntime) openLockIncidents(
	t *testing.T, ctx context.Context,
) []string {
	t.Helper()
	rows, err := rt.pool.Query(ctx, `SELECT causal_chain::text
		FROM sage.incidents WHERE database_name = $1 AND resolved_at IS NULL
		AND signal_ids = ARRAY['lock_contention']`, rt.name)
	if err != nil {
		t.Fatalf("query incidents: %v", err)
	}
	defer rows.Close()
	var chains []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatalf("scan: %v", err)
		}
		chains = append(chains, c)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read incidents: %v", err)
	}
	return chains
}
