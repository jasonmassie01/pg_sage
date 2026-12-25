package main

import (
	"context"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/api"
	"github.com/pg-sage/sidecar/internal/databricksauth"
	"github.com/pg-sage/sidecar/internal/store"
)

func (p WireParams) routerAuthPool() *pgxpool.Pool {
	// Meta mode has an explicit canonical control pool. Monitored
	// databases are replaceable and must never own auth or sessions.
	var authPool *pgxpool.Pool
	if p.MetaState != nil && p.MetaState.Pool != nil {
		authPool = p.MetaState.Pool
	} else if p.FleetMgr != nil {
		authPool = p.FleetMgr.PoolForDatabase("all")
	}
	if authPool == nil {
		authPool = p.Pool
	}
	return authPool
}

func (p WireParams) routerActions() *api.ActionDeps {
	// ActionDeps: standalone vs fleet.
	var actionDeps *api.ActionDeps
	if p.Actions.Store != nil && p.Actions.Executor != nil {
		actionDeps = &api.ActionDeps{
			Store:    p.Actions.Store,
			Executor: p.Actions.Executor,
		}
	} else if p.FleetMgr != nil {
		actionDeps = &api.ActionDeps{
			Fleet: p.FleetMgr,
		}
	}

	return actionDeps
}

// YAML fleet has no stable control database for lifecycle routes.
func (p WireParams) routerDatabases() *api.DatabaseDeps {
	if p.MetaState != nil && p.MetaState.Store != nil {
		return p.metaRouterDatabases()
	}
	if p.Pool != nil && (p.Cfg == nil || !p.Cfg.IsFleet()) {
		return &api.DatabaseDeps{Store: store.NewDatabaseStore(p.Pool, nil)}
	}
	return nil
}

func (p WireParams) metaRouterDatabases() *api.DatabaseDeps {
	metaState := p.MetaState
	return &api.DatabaseDeps{
		PrepareInBackground: metaState.preparation != nil,
		Store:               metaState.Store,
		Fleet:               p.FleetMgr,
		Discovery:           store.NewDiscoveryStore(metaState.Pool),
		ApplyCreate: func(
			ctx context.Context, input store.DatabaseInput, createdBy int,
		) (*store.DatabaseRecord, error) {
			if p.FleetMgr == nil {
				return nil, fmt.Errorf("fleet manager is unavailable")
			}
			return applyMetaDatabaseCreate(
				ctx, p.FleetMgr, metaState, input, createdBy,
			)
		},
		ApplyUpdate: func(
			ctx context.Context, id int,
			oldRec store.DatabaseRecord, input store.DatabaseInput,
		) (*store.DatabaseRecord, error) {
			if p.FleetMgr == nil {
				return nil, fmt.Errorf("fleet manager is unavailable")
			}
			return applyMetaDatabaseUpdate(
				ctx, p.FleetMgr, metaState, id, oldRec, input,
			)
		},
		ApplyDelete: func(
			ctx context.Context, id int, rec store.DatabaseRecord,
		) error {
			if p.FleetMgr == nil {
				return fmt.Errorf("fleet manager is unavailable")
			}
			return applyMetaDatabaseDelete(
				ctx, p.FleetMgr, metaState, id, rec,
			)
		},
	}
}

func (p WireParams) routerMiddleware(sessionPool *pgxpool.Pool) []func(http.Handler) http.Handler {
	// Build middlewares. NewRouterFullRuntime applies this slice in reverse,
	// so the limiter must be first to run before auth performs a DB lookup.
	middlewares := make([]func(http.Handler) http.Handler, 0, 2)
	if p.RateLimiter != nil {
		middlewares = append(middlewares, apiRateLimit(p))
	}
	if p.DatabricksAppAuth != nil {
		middlewares = append(middlewares,
			api.DatabricksAppAuthMiddleware(sessionPool, *p.DatabricksAppAuth))
	} else {
		middlewares = append(middlewares, api.SessionAuthMiddleware(sessionPool))
	}

	return middlewares
}

func (p WireParams) routerRuntime(authPool, sessionPool *pgxpool.Pool, callSites *api.CallSiteSource,
	autonomy *api.AutonomyDeps, specialistHandler http.Handler,
	specialistAudit specialistAuditReader) *api.RuntimeDeps {
	deps := &api.RuntimeDeps{
		DatabricksAppAuth: p.DatabricksAppAuth != nil,
		SessionPool:       sessionPool,
		ConfigController:  p.Config,
		ConfigBase:        p.ConfigBase,
		ConfigBaseLoader:  p.ConfigBaseLoader,
		LLMBudgets:        p.LLMBudgets,
		TelemetryStatus:   lakebaseTelemetryStatuses,
		TelemetryHistory:  lakebaseTelemetryHistory,
		LakebaseWaitLoad:  lakebaseWaitLoad, // market-01b
		CallSites:         callSites,        // pr-01a
		// Expiry times and failure classes only; never tokens (databricks-06).
		LakebaseCredentials:  databricksauth.CredentialStatuses,
		LakebaseEndpointInfo: databricksauth.EndpointInfoFor,
		// Same key and policy as the runtime dispatchers (G7-B20/B21).
		NotificationSecretKey:         notificationSecretKey(authPool),
		NotificationPreviousSecretKey: notificationPreviousSecretKey(authPool),
		NotificationTargetPolicy:      notificationTargetPolicy(),
		CaseTicketSync:                p.CaseTicketSync, // market-14
		SecretsPosture:                secretsPostureSource(authPool),
		DisableConfigWrites: p.Cfg != nil && p.Cfg.IsFleet() &&
			!p.Cfg.HasMetaDB(),
		MCPHandler: p.MCPHandler,
		MCPOAuth:   mcpOAuthValidator(p.Cfg, p.FleetMgr, authPool),
		Audit:      auditAPIDeps(p.Cfg, authPool),
		// evid-02c: keys the workload pack model tier's identifier hashing.
		WorkloadPseudonymKey: workloadPseudonymKey(authPool),
		Autonomy:             autonomy,
		Ask:                  askServices(),
		Specialist:           specialistHandler,
		// Look-alikes and leader status (fleet learning).
		FleetLearning: fleetLearningAPI{},
		// The request audit of the Postgres-specialist contract.
		SpecialistAudit: specialistAudit,
	}
	p.attachRouterServices(deps, authPool)
	return deps
}

func (p WireParams) attachRouterServices(deps *api.RuntimeDeps, authPool *pgxpool.Pool) {
	deps.AgentEnvironments = agentEnvironmentService(p.Cfg, p.FleetMgr, p.MetaState)
	// Kill switch, freeze and unfreeze (agent_kill_wiring.go).
	deps.AgentKill = lateKillSwitch{cfg: p.Cfg, mgr: p.FleetMgr, meta: p.MetaState}
	// An agent's activity (agent_broker_wiring.go).
	deps.AgentActivity = agentActivityAPI{}
	// Agent grants and capability requests (agent_grants_wiring.go).
	deps.AgentGrants = agentGrantAPI(p.Cfg, p.FleetMgr, p.MetaState)
	deps.AgentRoles = roleSetup(p)
	// tls_expiring in /ready details when the API serves TLS.
	deps.TLSExpiring = apiTLSExpiringFunc(apiTLS)
	// GET /metrics on this listener (prometheus.serve_on_api).
	deps.Metrics = apiMetricsRoute(p, authPool)
	// Where restore drill rows live (drill-01d).
	deps.RestoreDrillResults = restoreDrillResults(p.Cfg, p.FleetMgr, p.MetaState)
	deps.RestoreTest = lateRestoreTest{mgr: p.FleetMgr}
}
