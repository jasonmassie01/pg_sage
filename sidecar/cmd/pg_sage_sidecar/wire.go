package main

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/api"
	"github.com/pg-sage/sidecar/internal/ask"
	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/evidence/workpack"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/llm"
	"github.com/pg-sage/sidecar/internal/outcomes"
	"github.com/pg-sage/sidecar/internal/querystore"
	"github.com/pg-sage/sidecar/internal/rollout"
	"github.com/pg-sage/sidecar/internal/selfbudget"
	"github.com/pg-sage/sidecar/internal/shadow"
	"github.com/pg-sage/sidecar/internal/sre/probes"
	"github.com/pg-sage/sidecar/internal/store"
)

// WireParams captures all inputs for building the API router.
// Each field corresponds to a global variable or startup artifact
// that startAPIServer previously read directly.
type WireParams struct {
	DatabricksAppAuth *auth.DatabricksAppConfig
	Cfg               *config.Config
	Pool              *pgxpool.Pool // global pool (standalone or meta-db)
	FleetMgr          *fleet.DatabaseManager
	LLMMgr            *llm.Manager
	MetaState         *metaDBState
	Actions           struct {
		Store    *store.ActionStore
		Executor *executor.Executor
	}
	RateLimiter *RateLimiter
	Config      *config.ConfigController
	ConfigBase  *config.Config
	// ConfigBaseLoader reloads the current file config for override
	// deletes (G5-B03); nil falls back to ConfigBase.
	ConfigBaseLoader func() (*config.Config, error)
	// LLMBudgets covers every LLM client and the fleet budget (G3-B14).
	LLMBudgets api.LLMBudgetRegistry
	MCPHandler http.Handler
	// Only the running API server owns the process-wide ticket worker.
	CaseTicketSync bool
}

// WireResult holds the assembled router and resolved deps for
// inspection by tests.
type WireResult struct {
	Handler    http.Handler
	AuthPool   *pgxpool.Pool
	ActionDeps *api.ActionDeps
	DBDeps     *api.DatabaseDeps
	// Canary is the fleet canary service (nil without a fleet and a
	// control database); the API server sweeps its interrupted runs.
	Canary *rollout.CanaryService
}

// apiRateLimit is the API rate limiter: per platform identity in a
// Databricks App, per client address elsewhere.
func apiRateLimit(p WireParams) func(http.Handler) http.Handler {
	rl := p.RateLimiter
	return func(next http.Handler) http.Handler {
		if p.DatabricksAppAuth != nil {
			return databricksAppRateLimitMiddleware(rl, *p.DatabricksAppAuth, next)
		}
		return rateLimitMiddleware(rl, next)
	}
}

// wireRouter assembles the HTTP handler from the given params.
// This is the testable core extracted from startAPIServer.
func wireRouter(p WireParams) (WireResult, error) {
	authPool := p.routerAuthPool()
	sessionPool := sessionControlPool(p.MetaState, p.FleetMgr, p.Pool)

	actionDeps := p.routerActions()
	dbDeps := p.routerDatabases()
	middlewares := p.routerMiddleware(sessionPool)
	specialistHandler, specialistAudit := specialistAPIDeps(p.Cfg, p.FleetMgr, authPool)
	callSites, err := callSiteSource(p.Cfg) // pr-01a
	if err != nil {
		return WireResult{}, err
	}
	autonomy := autonomyAPIDeps(p.FleetMgr, authPool)
	// Auth audit retains the client address independently of App identity buckets.
	api.SetClientIPResolver(clientIP)
	// X-Forwarded-Proto marks a session cookie Secure only from a trusted proxy.
	api.SetForwardedProtoTrust(fromTrustedProxy)
	router, err := api.NewRouterFullRuntime(
		p.FleetMgr, p.Cfg, authPool, actionDeps, dbDeps,
		p.LLMMgr, p.routerRuntime(authPool, sessionPool, callSites,
			autonomy, specialistHandler, specialistAudit),
		middlewares...,
	)
	if err != nil {
		return WireResult{}, err
	}
	return WireResult{
		Handler:    router,
		AuthPool:   authPool,
		ActionDeps: actionDeps,
		DBDeps:     dbDeps,
		Canary:     autonomy.Canary,
	}, nil
}

func applyMetaDatabaseCreate(
	ctx context.Context,
	mgr *fleet.DatabaseManager,
	state *metaDBState,
	input store.DatabaseInput,
	createdBy int,
) (*store.DatabaseRecord, error) {
	if state.preparation != nil {
		return queueMetaCreate(ctx, mgr, state, input, createdBy)
	}
	return applyMetaDatabaseCreateWith(ctx, mgr, state, input.Name,
		func(ctx context.Context) (int, error) {
			return state.Store.Create(ctx, input, createdBy)
		})
}

// applyMetaDatabaseCreateWith registers the member create inserts as name:
// the row is deleted again when its runtime cannot be published.
func applyMetaDatabaseCreateWith(
	ctx context.Context,
	mgr *fleet.DatabaseManager,
	state *metaDBState,
	name string,
	create func(context.Context) (int, error),
) (*store.DatabaseRecord, error) {
	var id int
	var rec *store.DatabaseRecord
	var candidate *fleet.DatabaseInstance
	err := mgr.WithLifecycle(ctx, func(op *fleet.LifecycleMutation) (resultErr error) {
		if err := op.ValidateRegistration(name); err != nil {
			return err
		}
		id, resultErr = create(ctx)
		if resultErr != nil {
			return resultErr
		}
		defer func() {
			if resultErr != nil {
				resultErr = errors.Join(
					resultErr,
					state.Store.Delete(context.WithoutCancel(ctx), id),
				)
			}
		}()
		rec, resultErr = state.Store.Get(ctx, id)
		if resultErr != nil {
			return resultErr
		}
		candidate, resultErr = prepareStoreDatabase(ctx, state, *rec)
		if resultErr != nil {
			return resultErr
		}
		if resultErr = healthCheckStoreDatabase(ctx, candidate); resultErr != nil {
			return resultErr
		}
		return op.PublishRegistration(candidate)
	})
	if err != nil {
		err = errors.Join(err, cleanupManagedCandidate(candidate))
		return nil, err
	}
	updateInstanceFindings(context.Background(), candidate)
	logInfo("meta-db", "db %q: initialized", candidate.Name)
	return rec, nil
}

func applyMetaDatabaseUpdate(
	ctx context.Context,
	mgr *fleet.DatabaseManager,
	state *metaDBState,
	id int,
	oldRec store.DatabaseRecord,
	input store.DatabaseInput,
) (*store.DatabaseRecord, error) {
	if state.preparation != nil && oldRec.RunsRuntime() {
		return queueMetaUpdate(ctx, mgr, state, oldRec, input)
	}
	prospective := updatedDatabaseRecord(oldRec, input)
	prepare := func(ctx context.Context) (*fleet.DatabaseInstance, error) {
		connStr, err := state.Store.GetUpdateConnectionString(ctx, id, input)
		if err != nil {
			return nil, err
		}
		actionDSN, err := state.Store.GetUpdateActionConnectionString(ctx, id, input)
		action, err := classifyMemberAction(actionDSN, err, prospective.ActionUsername, connStr)
		if err != nil {
			return nil, err
		}
		return prepareStoreDatabaseConnection(ctx, prospective, connStr, action)
	}
	persist := func(ctx context.Context) error {
		return state.Store.Update(ctx, id, input)
	}
	candidate, retired, err := replaceManagedDatabase(
		ctx, mgr, oldRec.Name, prospective.Name,
		prepare, healthCheckStoreDatabase, persist,
	)
	if err != nil {
		return nil, err
	}
	if err := fleet.ShutdownInstance(ctx, retired); err != nil {
		logWarn("meta-db",
			"db %q: replacement published; old runtime still draining: %v",
			candidate.Name, err)
	}
	// After the drain: the old runtime's in-flight work may still count.
	if oldRec.Name != candidate.Name && mgr.GetInstance(oldRec.Name) == nil {
		forgetRemovedDatabase(oldRec.Name)
	}
	updateInstanceFindings(context.Background(), candidate)
	logInfo("meta-db", "db %q: replaced", candidate.Name)
	if rec, readErr := state.Store.Get(ctx, id); readErr == nil {
		return rec, nil
	}
	return &prospective, nil
}

func applyMetaDatabaseDelete(
	ctx context.Context,
	mgr *fleet.DatabaseManager,
	state *metaDBState,
	id int,
	rec store.DatabaseRecord,
) error {
	if rec.ID != id {
		return store.ErrRemovalChanged
	}
	retired, err := deleteManagedDatabase(
		ctx, mgr, id,
		func(ctx context.Context) error { return state.Store.DeleteReviewed(ctx, rec) },
	)
	if err != nil {
		return err
	}
	if state.preparation != nil {
		state.preparation.Stop(id)
	}
	if err := fleet.ShutdownInstance(context.WithoutCancel(ctx), retired); err != nil {
		logWarn("meta-db",
			"db %q: delete committed; runtime drain incomplete: %v",
			rec.Name, err)
	}
	// After the drain, unless the name was added back meanwhile.
	if mgr.GetInstance(rec.Name) == nil {
		forgetRemovedDatabase(rec.Name)
	}
	return nil
}

func deleteManagedDatabase(
	ctx context.Context,
	mgr *fleet.DatabaseManager,
	databaseID int,
	persist func(context.Context) error,
) (*fleet.DatabaseInstance, error) {
	var retired *fleet.DatabaseInstance
	err := mgr.WithLifecycle(ctx, func(op *fleet.LifecycleMutation) error {
		retired = op.CurrentByDatabaseID(databaseID)
		if err := persist(ctx); err != nil {
			return err
		}
		return op.DetachInstance(retired)
	})
	return retired, err
}

func replaceManagedDatabase(
	ctx context.Context,
	mgr *fleet.DatabaseManager,
	oldName, newName string,
	prepare func(context.Context) (*fleet.DatabaseInstance, error),
	health func(context.Context, *fleet.DatabaseInstance) error,
	persist func(context.Context) error,
) (*fleet.DatabaseInstance, *fleet.DatabaseInstance, error) {
	var candidate, retired *fleet.DatabaseInstance
	published := false
	err := mgr.WithLifecycle(ctx, func(op *fleet.LifecycleMutation) error {
		var err error
		retired, err = op.ValidateReplacement(oldName, newName, nil)
		if err != nil {
			return err
		}
		candidate, err = prepare(ctx)
		if err != nil {
			return err
		}
		if err = health(ctx, candidate); err != nil {
			return err
		}
		if err = persist(ctx); err != nil {
			return err
		}
		if err = op.PublishReplacement(oldName, retired, candidate); err != nil {
			return err
		}
		published = true
		return nil
	})
	if err != nil && candidate != nil && !published {
		err = errors.Join(err, cleanupManagedCandidate(candidate))
	}
	return candidate, retired, err
}

// forgetRemovedDatabase releases what the process keeps per database name
// once that name has left it (deleted, renamed or removed by a reload):
// the LLM budget share returns to the remaining databases (G5-B06), its
// Sage SRE probe queue series leave /metrics (sre-06), and the
// process-wide /metrics counters drop its series (observability-07), the
// LLM health counters included (observability-05), its workload
// evidence pack series (evid-02a), its hourly query rollup series
// (evid-01a) and its measured-outcome share (ux-02a).
func forgetRemovedDatabase(name string) {
	if fleetLLMBudget != nil {
		fleetLLMBudget.Unregister(name)
	}
	probes.ForgetQueueStats(name)
	executor.PruneCounts(name)
	shadow.Prune(name)
	llmHealth.prune(name)
	ask.ForgetDatabase(name)
	selfbudget.Process().ForgetDatabase(name)
	workpack.ForgetDatabase(name)
	querystore.ForgetRollupDatabase(name)
	outcomes.ForgetDatabase(name)
}

func cleanupManagedCandidate(candidate *fleet.DatabaseInstance) error {
	if candidate == nil {
		return nil
	}
	return fleet.ShutdownInstance(context.Background(), candidate)
}

func updatedDatabaseRecord(
	old store.DatabaseRecord, input store.DatabaseInput,
) store.DatabaseRecord {
	old.Name = input.Name
	old.Host = input.Host
	old.Port = input.Port
	old.DatabaseName = input.DatabaseName
	old.Username = input.Username
	old.SSLMode = input.SSLMode
	old.MaxConnections = input.MaxConnections
	old.Tags = input.Tags
	old.TrustLevel = input.TrustLevel
	old.ExecutionMode = input.ExecutionMode
	if input.Action != nil {
		old.ActionUsername = input.Action.Username
	}
	return old
}
