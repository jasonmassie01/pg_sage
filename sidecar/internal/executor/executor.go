package executor

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/notify"
	"github.com/pg-sage/sidecar/internal/permission"
	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/recommendation"
	"github.com/pg-sage/sidecar/internal/store"
	"github.com/pg-sage/sidecar/internal/verify"
)

// EventDispatcher sends notification events. Nil means no
// notifications (backward-compatible default).
type EventDispatcher interface {
	Dispatch(ctx context.Context, event notify.Event) error
}

// ActionProposer defines the subset of ActionStore the executor needs.
// Nil means auto mode (no queueing).
type ActionProposer interface {
	Propose(ctx context.Context, databaseID *int,
		findingID int, sql, rollbackSQL, risk string) (int, error)
}

type ActionMetadataProposer interface {
	ProposeWithMetadata(ctx context.Context, databaseID *int,
		findingID int, sql, rollbackSQL, risk string,
		meta store.ActionProposalMetadata) (int, error)
}

// PendingActionChecker is implemented by stores that can detect an existing
// unresolved proposal for the same finding.
type PendingActionChecker interface {
	HasPendingForFinding(ctx context.Context, findingID int) (bool, error)
}

// PendingActionSQLChecker is implemented by stores that can detect an
// unresolved proposal with the same SQL text.
type PendingActionSQLChecker interface {
	HasPendingForSQL(ctx context.Context, sql string) (bool, error)
}

// RejectedActionChecker is implemented by stores that can detect a recent
// operator rejection. Approval mode uses this to avoid immediately
// re-proposing an action the user just rejected.
type RejectedActionChecker interface {
	HasRecentlyRejectedForFinding(
		ctx context.Context, findingID int, cooldown time.Duration,
	) (bool, error)
	HasRecentlyRejectedForSQL(
		ctx context.Context, sql string, cooldown time.Duration,
	) (bool, error)
}

// maxConcurrentDDL is how many changes run at once on one database (own
// setting). The change and lease pools are sized from it.
const maxConcurrentDDL = 1

// Executor runs the autonomous remediation loop after each
// analyzer cycle.
type Executor struct {
	roleMemory      func() int64
	storage         StorageReader
	permissions     *permission.Store
	reviewRequested chan struct{}
	pool            *pgxpool.Pool
	// actionPool is the separate action identity (action_dsn); nil runs
	// everything on pool (actionDB, security-09).
	actionPool    *pgxpool.Pool
	pools         Pools // control, lease and change connections
	cfg           *config.Config
	recs          *recommendation.Store // durable recommendations (C07)
	rampStart     time.Time
	recentMu      sync.Mutex
	recentActions map[string]time.Time
	logFn         func(string, string, ...any)
	// roleLock serializes role budget changes cluster-wide (role_budget_exec.go);
	// isLeader gates the cluster-wide connection limit (nil: single process).
	roleLock           func(ctx context.Context, role string) (func(), error)
	isLeader           func() bool
	actionStore        ActionProposer
	execMode           string // auto, approval, manual
	dispatcher         EventDispatcher
	databaseName       string
	databaseID         *int
	settingWait        time.Duration // bounds reloaded-setting post-checks (0 = default)
	trustLevelOverride string
	trustCeiling       *TrustCeiling   // live operator ceiling (config-01)
	snapshotAge        time.Duration   // zero uses the five-minute index-build threshold
	ddlSem             chan struct{}   // limits concurrent DDL ops
	quiesced           atomic.Int32    // DDL slots a drain holds (Quiesce)
	analyzeSem         chan struct{}   // shared fleet-wide for ANALYZE
	justifier          ActionJustifier // optional LLM action justification (C4)
	policyMu           sync.RWMutex
	executorDisabled   bool
	emergencyStopFn    func(context.Context) bool // replaces StopState's read
	stopReader         func(context.Context) (EmergencyStopState, error)
	freeConnFn         func(context.Context) (int, error)
	policyGate         policy.Gate
	autonomy           policy.AutonomyLimiter // earned-autonomy ledger (M7)
	facts              policy.FactBinder      // confirmed facts (roadmap 2.3)
	agentDecider       policy.AgentDecider    // agent governance (spec §6.2)
	principalHold      PrincipalHold          // §6.2.7 cross-database re-check
	managedConfig      ManagedConfigAdapter
	indexVerification  *verifiedIndexLifecycle
	// methodResolver resolves verify.method for this database (lab-01c).
	methodResolver    *verify.MethodResolver
	hostCPU           HostCPUReader
	ioEvidence        IOEvidenceReader
	retainedCleanupMu sync.Mutex
	recordFailures    recordFailureLog // rate-limits record-failure logs (policy-01)
	resumeOnce        sync.Once
	inflight          inflightRegistry        // running work the emergency stop cancels
	leaseQueueCfg     policy.LeaseQueueConfig // serialize_mode queue bounds
	postDDLMu         sync.RWMutex
	postDDLHook       func(context.Context) error
	// retriesReopened is set once the startup sweep of transient unverifiable
	// watches from before observation retries has succeeded (executor-02).
	retriesReopened atomic.Bool
	// approvedRunner runs approved queue items its runners own (Sage SRE
	// M5, plan steps plan-02a).
	approvedRunner approvedRunnerSlot
	// replaceWatch and replaceHooks: the replace action's verification
	// watches and its test seams (roadmap 2.3).
	replaceWatch replaceWatchSet
	replaceHooks replaceHooks
	// remnantHooks: the CONCURRENTLY remnant handler's test seams.
	remnantHooks remnantHooks
	// indexDropHooks: the index drop check's test seam.
	indexDropHooks indexDropHooks
	unusedNow      func() time.Time
	// vacuumHooks: the watched VACUUM's test seams (vacuum-05).
	vacuumHooks vacuumHooks
	// clock reads the monitored database's clock for windows over the
	// samples it stamps; nil reads pool (executor-31).
	clock dbClock
	// exposureMode reads the standing document's exposure mode (nil:
	// shadow); exposureHistory and revokeWindow are the reader
	// verification's statement history and window (fleetpol-02b).
	exposureMode    func(context.Context) (string, error)
	exposureHistory queryObserver
	revokeWindow    time.Duration

	// monitors tracks background MonitorAndRollback goroutines so
	// Shutdown can wait for them. shutdownCh is closed to signal
	// monitors to abort their rollback window early.
	monitors     sync.WaitGroup
	shutdownCh   chan struct{}
	shutdownMu   sync.Mutex
	shuttingDown bool
}

// WithAnalyzeSemaphore wires a shared process-wide semaphore
// used to serialize ANALYZE actions across every database
// managed by the sidecar. nil is safe and disables gating.
func (e *Executor) WithAnalyzeSemaphore(sem chan struct{}) {
	e.analyzeSem = sem
}

// WithPolicyGate installs the standing-policy gate. Once installed, every
// background candidate is authorized exclusively by this gate.
func (e *Executor) WithPolicyGate(gate policy.Gate) {
	e.policyMu.Lock()
	defer e.policyMu.Unlock()
	e.policyGate = gate
}

// WithManagedConfigAdapter installs the provider-specific configuration
// integration used instead of ALTER SYSTEM on managed PostgreSQL services.
// A managed configuration change fails closed when no adapter is installed.
func (e *Executor) WithManagedConfigAdapter(adapter ManagedConfigAdapter) {
	e.policyMu.Lock()
	defer e.policyMu.Unlock()
	e.managedConfig = adapter
}

func (e *Executor) WithPostDDLHook(hook func(context.Context) error) {
	e.postDDLMu.Lock()
	defer e.postDDLMu.Unlock()
	e.postDDLHook = hook
}

// StandingPolicyGate returns the exact gate used by autonomous executor work.
// External intent surfaces must reuse this instance instead of recreating
// authorization logic.
func (e *Executor) StandingPolicyGate() policy.Gate {
	if e == nil {
		return nil
	}
	e.policyMu.RLock()
	defer e.policyMu.RUnlock()
	return e.policyGate
}

// New creates a new Executor. Its candidates are the durable
// recommendations in pool's sage schema.
func New(
	pool *pgxpool.Pool,
	cfg *config.Config,
	rampStart time.Time,
	logFn func(string, string, ...any),
) *Executor {
	executor := &Executor{
		reviewRequested: make(chan struct{}, 1),
		pool:            pool,
		cfg:             cfg,
		recs:            newRecommendationStore(pool),
		rampStart:       rampStart,
		recentActions:   make(map[string]time.Time),
		logFn:           logFn,
		execMode:        "auto",
		ddlSem:          make(chan struct{}, maxConcurrentDDL),
		shutdownCh:      make(chan struct{}),
	}
	executor.roleLock = executor.clusterRoleLock
	executor.configureIndexVerification()
	executor.checkRollbackContracts()
	return executor
}

// Shutdown signals in-flight rollback monitors to abort their
// wait window and waits until they have returned (or the
// provided context is done, whichever comes first). After
// Shutdown returns, RunCycle must not be called again.
func (e *Executor) Shutdown(ctx context.Context) error {
	e.shutdownMu.Lock()
	if !e.shuttingDown {
		e.shuttingDown = true
		close(e.shutdownCh)
	}
	e.shutdownMu.Unlock()

	done := make(chan struct{})
	go func() {
		e.monitors.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// startRollbackMonitor registers a background monitor only while the
// executor still accepts work. Holding shutdownMu across WaitGroup.Add makes
// Add mutually exclusive with Shutdown starting Wait, as required by the
// sync.WaitGroup contract.
func (e *Executor) startRollbackMonitor(run func()) bool {
	if run == nil {
		return false
	}
	e.shutdownMu.Lock()
	defer e.shutdownMu.Unlock()
	if e.shuttingDown {
		return false
	}
	e.monitors.Add(1)
	go func() {
		defer e.monitors.Done()
		run()
	}()
	return true
}

// WithActionStore sets the action store and execution mode.
// This enables approval/manual mode queueing.
func (e *Executor) WithActionStore(
	as ActionProposer, mode string,
) {
	e.actionStore = as
	if mode != "" {
		e.SetExecutionMode(mode)
	}
}

// WithDispatcher sets the notification dispatcher. Nil is safe
// and means no notifications are sent (default).
func (e *Executor) WithDispatcher(d EventDispatcher) {
	e.dispatcher = d
}

// WithDatabaseName sets the database name included in events and in
// /metrics, where it also names the executor's pool (observability-04).
func (e *Executor) WithDatabaseName(name string) {
	e.databaseName = name
	bindMetricsPool(e.pool, name)
}

// SetTrustLevel overrides the global trust level for this
// executor instance. Empty string clears the override.
// Returns an error if the level is not one of config.TrustLevels.
func (e *Executor) SetTrustLevel(level string) error {
	if level != "" && !config.IsTrustLevel(level) {
		return fmt.Errorf("invalid trust level: %q", level)
	}
	e.policyMu.Lock()
	e.trustLevelOverride = level
	e.policyMu.Unlock()
	return nil
}

// TrustLevel returns the effective trust level for this executor.
func (e *Executor) TrustLevel() string {
	e.policyMu.RLock()
	override := e.trustLevelOverride
	e.policyMu.RUnlock()
	if override != "" {
		return override
	}
	config.RLockForHotReload()
	defer config.RUnlockForHotReload()
	return e.cfg.Trust.Level
}

// SetExecutionMode changes the execution mode at runtime.
func (e *Executor) SetExecutionMode(mode string) {
	e.policyMu.Lock()
	e.execMode = mode
	e.policyMu.Unlock()
}

// ExecutionMode returns the current execution mode.
func (e *Executor) ExecutionMode() string {
	e.policyMu.RLock()
	defer e.policyMu.RUnlock()
	return e.execMode
}

// SetExecutorEnabled applies the per-database executor hard gate. Enabling
// also releases the latch CancelInFlight set, so work may start again.
func (e *Executor) SetExecutorEnabled(enabled bool) {
	e.policyMu.Lock()
	e.executorDisabled = !enabled
	e.policyMu.Unlock()
	if enabled {
		e.inflight.release()
	}
}

// ExecutorEnabled reports whether mutation and queueing are enabled.
func (e *Executor) ExecutorEnabled() bool {
	e.policyMu.RLock()
	defer e.policyMu.RUnlock()
	return !e.executorDisabled
}

// effectiveExecMode returns the explicitly configured mode. Trust is an
// independent ceiling and never promotes manual mode to auto.
func (e *Executor) effectiveExecMode() string {
	return e.ExecutionMode()
}
