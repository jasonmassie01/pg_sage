package api

import (
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/llm"
)

func registerScopedAPI(apiMux *http.ServeMux, mgr *fleet.DatabaseManager, cfg *config.Config,
	pool *pgxpool.Pool, actions *ActionDeps, dbDeps *DatabaseDeps,
	llmMgr *llm.Manager, rt RuntimeDeps) {
	registerAuthModeRoute(apiMux, rt.DatabricksAppAuth)
	route(apiMux, "GET /api/v1/reachability", gatePublic, reachabilityHandler(rt.sessions(pool)))
	registerFleetScopedRoutes(apiMux, mgr, cfg, pool, llmMgr, rt)
	if pool != nil {
		registerControlPoolRoutes(apiMux, mgr, cfg, pool, rt)
	}
	if actions != nil && (actions.Store != nil || actions.Fleet != nil) {
		registerActionRoutes(apiMux, actions, mgr)
	}
	if mgr != nil {
		registerChangeDecisionRoutes(apiMux, mgr, cfg, pool, rt)
	}
	if dbDeps != nil && dbDeps.Store != nil {
		registerDatabaseRoutes(apiMux, dbDeps)
	}
	registerAuditRoutes(apiMux, fleetAuditDeps(rt.Audit, mgr, pool))
}

func registerAgentScopedRoutes(apiMux *http.ServeMux, mgr *fleet.DatabaseManager,
	pool *pgxpool.Pool, rt RuntimeDeps) {
	registerAgentClassRoutes(apiMux, mgr)
	registerAgentEnvRoutes(apiMux, rt.AgentEnvironments)
	registerAgentKillRoutes(apiMux, rt.AgentKill, pool)
	registerAgentActivityRoutes(apiMux, rt.AgentActivity)
	registerRoleSetup(apiMux, rt.AgentRoles)
	registerAgentGrantRoutes(apiMux, rt.AgentGrants)
}
