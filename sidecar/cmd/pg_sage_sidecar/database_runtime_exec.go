package main

import (
	"sync"
	"time"

	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/permission"
	"github.com/pg-sage/sidecar/internal/retention"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/store"
)

// startExecution builds the executor behind the standing policy gate, then
// the workers that act on it: provider observability, continuous autonomy,
// action expiry and the HA-gated orchestrator (executor, briefing and
// retention cycles).
func (rt *databaseRuntime) startExecution() {
	rt.buildExecutor()
	rt.startVerifierBacktest()
	rt.startAutonomyLoops()
	obs, providerLogs := startProviderObservability(
		rt.ctx, rt.workers, rt.spec.Pool, rt.cfg, rt.executor, rt.rca,
	)
	rt.attachProviderObservability(obs)
	if providerLogs {
		rt.providerLogs.Store(true)
	}
	rt.startCloudTelemetry()
	rt.startProviderAdvice()
	rt.startLakebaseTelemetry()
	// Autonomous index builds earn load admission from pg-side IO (D6).
	if startIOAdmission(rt.ctx, rt.workers, rt.spec.Pool, rt.cfg,
		rt.spec.Name, rt.executor) != nil {
		rt.note("io_admission")
	}
	if err := startInstanceAutonomy(
		rt.ctx, rt.workers, rt.spec.Pool, rt.cfg, rt.spec.Name, rt.executor,
		rt.freezeCustodian(), rt.ha, rt.diskCapacity(),
	); err != nil {
		logError(rt.spec.Scope, "db %q: continuous autonomy unavailable: %v",
			rt.spec.Name, err)
	} else {
		rt.note("autonomy")
	}
	if rt.rca != nil {
		rt.rca.WithActionStore(rt.actions)
		if rt.dispatcher != nil {
			rt.rca.WithDispatcher(rt.dispatcher)
		}
	}
	rt.start(func() {
		store.StartActionExpiry(rt.ctx, rt.actions, logStructuredWrapper)
	})
	rt.startRuntimeCycles()
}

// buildExecutor wires the executor identically in every mode: ramp start,
// ANALYZE semaphore, managed-config adapter, action store and execution
// mode, the standing policy gate (the only authority), per-database trust
// and executor gates, notifications and justification.
func (rt *databaseRuntime) buildExecutor() {
	rampStart, err := schema.PersistTrustRampStart(rt.ctx, rt.spec.Pool, configRampStart)
	if err != nil {
		logWarn(rt.spec.Scope, "db %q: trust ramp start: %v", rt.spec.Name, err)
		rampStart = time.Now()
	}
	ex := executor.New(rt.spec.Pool, rt.cfg, rampStart, logStructuredWrapper).
		WithActionPool(rt.spec.ActionPool).
		WithPools(executor.Pools{Control: rt.pools.Control, Lease: rt.pools.Lease,
			Change: rt.pools.Change})
	ex.WithRoleMemory(func() int64 { return rt.hostMemory().TotalBytes })
	ex.WithAnalyzeSemaphore(ensureAnalyzeSemaphore())
	if rt.cloud != nil {
		ex.SetStorage(rt.cloud)
	}
	// A role's connection limit is cluster-wide: only the fleet leader sets it.
	ex.WithLeaderCheck(func() bool { return currentFleetLeader().IsLeader() })
	rt.azureParams = installAzureManagedConfig(ex,
		azureTargetConfig(cfg, rt.spec.Config.CloudResource.Azure), rt.provider,
		rt.spec.Pool.Config().ConnConfig.Host, rt.spec.Scope)
	rt.actions = store.NewActionStore(rt.spec.Pool)
	ex.WithActionStore(rt.actions, rt.spec.ExecMode)
	policyDatabaseID := rt.recordID()
	if err := ex.SetTrustLevel(rt.spec.Config.TrustLevel); err != nil {
		logWarn(rt.spec.Scope, "db %q: invalid trust level %q: %v",
			rt.spec.Name, rt.spec.Config.TrustLevel, err)
	}
	ex.SetExecutorEnabled(rt.spec.Config.IsExecutorEnabled())
	// Earned autonomy (M7) restricts the gate built just below. It carries
	// over the autonomy this database's settings (applied above) grant.
	rt.installAutonomy(ex)
	rt.installPermission(ex)
	ex.WithFactBinder(rt.factBinder())
	installAgentGovernance(ex, rt.spec.Name)
	if err := ex.EnableStandingPolicyWithStore(
		rt.ctx, rt.spec.ControlPool, cfg.Policy.Profile, policyDatabaseID,
	); err != nil {
		logError(rt.spec.Scope, "db %q: standing policy unavailable; executor is "+
			"fail-closed: %v", rt.spec.Name, err)
	}
	if rt.dispatcher != nil {
		ex.WithDispatcher(executorDispatcher(rt.dispatcher, rt.spec.Pool, rt.spec.Name, ex))
	}
	ex.WithDatabaseName(rt.spec.Name)
	if rt.generalLLM != nil {
		ex.WithJustifier(rt.generalLLM)
	}
	rt.executor = ex
}

func (rt *databaseRuntime) installPermission(ex *executor.Executor) {
	db := rt.controlPool()
	if rt.cfg.HasMetaDB() {
		db = rt.spec.ControlPool
	}
	file := rt.spec.Config.Permission
	if file == "" {
		file = rt.cfg.Defaults.Permission
	}
	s := permission.NewStore(db, rt.controlPool(), rt.spec.Name, file)
	ex.WithPermission(s)
	enabled := ex.ExecutorEnabled()
	legacy := permission.Legacy{TrustLevel: ex.TrustLevel(), ExecutionMode: ex.ExecutionMode(),
		ExecutorEnabled: &enabled}
	if err := s.Initialize(rt.ctx, legacy); err != nil {
		logWarn(rt.spec.Scope, "db %q: permission unavailable, holding changes: %v", rt.spec.Name, err)
	}
}

// logExecutorSettings records the executor's safety wiring once the
// runtime is complete, so an operator can compare modes from the logs.
func (rt *databaseRuntime) logExecutorSettings() {
	s := rt.executor.RuntimeSettings()
	logInfo(rt.spec.Scope, "db %q: executor provider=%s trust=%s mode=%s enabled=%t "+
		"gate=%t managed_config=%t io_admission=%t", rt.spec.Name, s.Provider,
		s.TrustLevel, s.ExecutionMode, s.ExecutorEnabled, s.PolicyGate,
		s.ManagedConfig, s.IOEvidence)
}

var analyzeSemMu sync.Mutex

// ensureAnalyzeSemaphore returns the process-wide ANALYZE semaphore,
// sizing it on first use so a runtime never runs without the bound.
func ensureAnalyzeSemaphore() chan struct{} {
	analyzeSemMu.Lock()
	defer analyzeSemMu.Unlock()
	if analyzeSem == nil {
		analyzeSem = newAnalyzeSemaphore()
	}
	return analyzeSem
}

func (rt *databaseRuntime) startRuntimeCycles() {
	rt.brief = rt.newBriefingWorker()
	briefingWorkers.track(rt.ctx, rt.brief) // live briefing.* changes (llm-06)
	deps := fleetCycleDeps{
		name: rt.spec.Name, ha: rt.ha, exec: rt.executor, plans: rt.buildPlanEngine(),
		review: rt.executor.ReviewRequests(),
		brief:  cycleBriefing(cfg, rt.brief),
		cleaner: retention.New(rt.spec.Pool, cfg, logStructuredWrapper).
			WithMonitoring(configController.MonitorSource(rt.cfg, rt.spec.Config)).
			WithControlPool(rt.spec.ControlPool),
		interval: orchestratorInterval(rt.cfg),
	}
	rt.start(func() { fleetDBOrchestrator(rt.ctx, deps) })
	if rt.ha != nil {
		rt.start(rt.recoverInterruptedChanges)
	}
	if rt.analyzer != nil {
		rt.start(rt.reviewAfterCheck)
	}
	rt.note("briefing+retention")
}

// The first permission edit can precede the first recommendations. A buffered
// completion survives either start order. Wake the existing HA-aware worker
// for an explicit Ask only. Never accelerate unattended changes on startup.
func (rt *databaseRuntime) reviewAfterCheck() {
	store := rt.executor.PermissionStore()
	if store == nil {
		return
	}
	for {
		select {
		case <-rt.ctx.Done():
			return
		case <-rt.analyzer.ReviewReady():
			row, err := store.Read(rt.ctx)
			if err == nil && row.Level == permission.AskMe && row.Source != "upgrade" {
				rt.executor.RequestReview()
			}
		}
	}
}

// Restart while CREATE INDEX is running must not wait an entire analyzer
// interval. Never run scheduled jobs or another execution cycle here.
func (rt *databaseRuntime) recoverInterruptedChanges() {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for rt.ctx.Err() == nil {
		open, err := rt.executor.HasOpenChanges(rt.ctx)
		if err == nil && !open {
			return
		}
		if err == nil && !checkHA(rt.ctx, rt.ha) && !haNotWritable(rt.ha) {
			_, err = rt.executor.RecoverChanges(rt.ctx)
		}
		if err != nil && rt.ctx.Err() == nil {
			logWarn(rt.spec.Scope, "db %q: reconcile interrupted changes: %v", rt.spec.Name, err)
		}
		select {
		case <-rt.ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
