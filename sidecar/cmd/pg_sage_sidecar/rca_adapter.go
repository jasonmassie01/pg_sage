package main

import (
	"context"
	"sync"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/analyzer"
	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/rca"
	"github.com/pg-sage/sidecar/internal/sre/probes"
)

// rcaAdapter bridges *rca.Engine (which returns []rca.Incident)
// to the analyzer.RCAEngine interface (which returns nothing). It owns
// the engine's lifecycle context and durable store: every cycle first
// ensures the engine has loaded its open incidents from sage.incidents,
// and skips analysis when that state cannot be loaded (R04).
//
// The adapter is also the single registration point of Sage SRE for a
// database: buildDatabaseRuntime creates it for every mode (standalone,
// YAML fleet, meta-db). It starts the lock-chain fast path on the
// instance worker group and attaches the catalog probe runner used for
// narration evidence.
type rcaAdapter struct {
	e     *rca.Engine
	ctx   context.Context
	pool  *pgxpool.Pool
	logFn func(string, string, ...any)

	fastPath      *rca.LockChainTicker
	logFastPath   *rca.LogSignalTicker
	probes        *probes.Runner
	lockObs       *analyzer.LockChainObserver
	lockPublisher *analyzer.Analyzer
}

var _ analyzer.RCAEngine = (*rcaAdapter)(nil)

// sreProbeLimiter bounds catalog probes across the whole sidecar.
var sreProbeLimiter = probes.NewLimiter(probes.MaxSidecarConcurrency)

// rcaAdapterDeps is one database's RCA wiring.
type rcaAdapterDeps struct {
	ctx     context.Context
	eng     *rca.Engine
	pool    *pgxpool.Pool
	name    string // the identity the executor and notifications use
	cfg     *config.Config
	logFn   func(string, string, ...any)
	workers *sync.WaitGroup // the instance worker group
	// probes is the database's catalog probe runner, shared with the
	// Sage SRE investigator (one probe at a time per database). Nil
	// leaves narration without probe evidence.
	probes *probes.Runner
	// logSource hands critical log signals to the log fast path; nil
	// (no log watcher) leaves log signals to the analyzer cycle.
	logSource rca.CriticalLogSource
	// lockObs records each fast-path observation for the migration
	// detector, which nudges the fast path through it; nil records none.
	lockObs       *analyzer.LockChainObserver
	lockPublisher *analyzer.Analyzer
}

// newRCAAdapter binds the engine to its database identity, store and
// lifecycle context, attaches the probe runner and starts the fast path.
func newRCAAdapter(d rcaAdapterDeps) *rcaAdapter {
	d.eng.WithDatabaseName(d.name)
	a := &rcaAdapter{e: d.eng, ctx: d.ctx, pool: d.pool, logFn: d.logFn,
		probes: d.probes, lockObs: d.lockObs, lockPublisher: d.lockPublisher}
	if a.probes != nil {
		d.eng.WithProbes(a.probes)
	}
	a.startFastPath(d.cfg, d.workers)
	a.startLogFastPath(d.cfg, d.workers, d.logSource)
	return a
}

func (a *rcaAdapter) Analyze(
	current *collector.Snapshot,
	previous *collector.Snapshot,
	cfg *config.Config,
	lockChainFindings []analyzer.Finding,
) {
	if err := a.e.Hydrate(a.ctx, a.pool); err != nil {
		a.logFn("WARN", "rca: skipping cycle, incident state not "+
			"loaded: %v", err)
		return
	}
	a.e.AnalyzeContext(a.ctx, current, previous, cfg, lockChainFindings)
}

func (a *rcaAdapter) PersistIncidents(
	ctx context.Context,
	pool *pgxpool.Pool,
) error {
	return a.e.PersistIncidents(ctx, pool)
}

// startFastPath runs the lock-chain fast path on the instance worker
// group until the adapter's lifecycle context ends. It starts at
// registration: the analyzer's first cycle usually runs before the
// collector's first snapshot and skips RCA, which delayed the fast path
// by a whole analyzer interval. rca.lock_chain_interval_seconds = 0
// disables it.
func (a *rcaAdapter) startFastPath(cfg *config.Config, workers *sync.WaitGroup) {
	interval := cfg.RCA.LockChainInterval()
	switch {
	case interval <= 0:
		a.logFn("INFO", "rca: lock-chain fast path disabled")
		return
	case a.pool == nil || workers == nil:
		a.logFn("WARN", "rca: lock-chain fast path not started: no store "+
			"or worker group")
		return
	}
	probe := func(ctx context.Context) ([]analyzer.Finding, error) {
		return a.probeSessionActions(ctx, cfg)
	}
	a.fastPath = rca.NewLockChainTicker(a.e, a.pool, probe, interval, a.logFn)
	fast := a.fastPath
	fast.WatchWaits(a.lockObs, cfg.Analyzer.LockChain.SafePatterns...)
	a.lockObs.SetNudger(func() { fast.Nudge() })
	startInstanceWorker(workers, func() { a.fastPath.Run(a.ctx) })
	a.logFn("INFO", "rca: lock-chain fast path every %s", interval)
}

// startLogFastPath runs the log fast path (rca-06) on the instance worker
// group: critical log lines open incidents and notify within
// rca.log_fast_path_interval_seconds instead of the analyzer interval.
// No log source, or an interval of 0, leaves it off.
func (a *rcaAdapter) startLogFastPath(
	cfg *config.Config, workers *sync.WaitGroup, src rca.CriticalLogSource,
) {
	interval := cfg.RCA.LogFastPathInterval()
	switch {
	case src == nil:
		return
	case interval <= 0:
		a.logFn("INFO", "rca: log fast path disabled")
		return
	case a.pool == nil || workers == nil:
		a.logFn("WARN", "rca: log fast path not started: no store or "+
			"worker group")
		return
	}
	a.logFastPath = rca.NewLogSignalTicker(a.e, a.pool, src, interval, a.logFn)
	startInstanceWorker(workers, func() { a.logFastPath.Run(a.ctx) })
	a.logFn("INFO", "rca: log fast path every %s", interval)
}
