package main

import (
	"github.com/pg-sage/sidecar/internal/config"
	"net/http"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/api"
	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/store"
)

func initFleetAndAPI() {
	if fleetMgr == nil {
		fleetMgr = fleet.NewManager(cfg)
	}
	// fleet-09: follow stops and resumes made in SQL (sage.emergency_stop)
	// and retry stops that could not be saved.
	go fleetMgr.RunStopReconcile(shutdownCtx, fleet.StopReconcileInterval)
	// footprint-07: the process CPU budget is checked once, not per database.
	startProcessCPUWatch(shutdownCtx, fleetMgr)

	// Every mode's init registered its database runtimes.
	startMCPRuntime()

	startAPIServer(rateLimiterInstance)

	// Start session cleaner against the same canonical control pool that
	// owns authentication. Monitored pools are replaceable in meta mode.
	sessionPool := sessionControlPool(globalMetaState, fleetMgr, pool)
	if sessionPool != nil {
		go auth.StartSessionCleaner(
			shutdownCtx, sessionPool, time.Hour,
		)
	}
}

func startAPIServer(rl *RateLimiter) {
	if rl == nil {
		logError("api", "rate limiter unavailable; refusing to start API server")
		return
	}
	configureAPIProcessHooks()
	result, err := wireRouter(WireParams{
		DatabricksAppAuth: databricksAppAuth,
		CaseTicketSync:    true,
		Cfg:               cfg,
		Pool:              pool,
		FleetMgr:          fleetMgr,
		LLMMgr:            llmMgr,
		MetaState:         globalMetaState,
		Actions: struct {
			Store    *store.ActionStore
			Executor *executor.Executor
		}{
			Store:    actionStore,
			Executor: exec,
		},
		RateLimiter:      rl,
		Config:           configController,
		ConfigBase:       configBase,
		ConfigBaseLoader: loadFileConfigBase,
		LLMBudgets:       llmBudgetRegistry(),
		MCPHandler:       mcpHTTPHandler(),
	})
	if err != nil {
		logError("api", "refusing to start API server: %v", err)
		os.Exit(1)
	}
	if err := checkMetricsOnAPI(cfg, result.AuthPool); err != nil {
		logError("startup", "%v", err)
		os.Exit(1)
	}
	startAuthPoolServices(result.AuthPool)
	if store := sharedNotifyStore(result.AuthPool); store != nil && shutdownCtx != nil && fleetMgr != nil {
		go store.RunSummaries(shutdownCtx, api.InitialChannels(fleetMgr), func(id int) {
			logWarn("notify", "unable to queue first update for channel %d, will retry", id)
		})
	}
	if result.Canary != nil {
		go recoverInterruptedCanaries(result.Canary, result.AuthPool)
	}
	startTLSExpiryWatch(shutdownCtx, apiTLS, tlsExpiryCheckInterval)
	startupPage.publish(result.Handler)
	logAPIReady(apiServer.Addr)
}

// sessionControlPool is where sign-in, sessions and /ready live: the meta
// database's pool, else the control pool of the primary database.
func sessionControlPool(
	metaState *metaDBState,
	mgr *fleet.DatabaseManager,
	fallback *pgxpool.Pool,
) *pgxpool.Pool {
	if metaState != nil && metaState.Pool != nil {
		return metaState.Pool
	}
	if mgr != nil {
		if fleetPool := mgr.ControlForDatabase("all"); fleetPool != nil {
			return fleetPool
		}
	}
	return fallback
}

// configureAPIProcessHooks installs the process shutdown context and, under
// a declared supervisor, the restart hook the API router uses.
func configureAPIProcessHooks() {
	// Wire the process shutdown context into router-owned
	// goroutines (OAuth CSRF state cleaner) so they exit on
	// SIGINT/SIGTERM instead of leaking.
	api.SetShutdownContext(shutdownCtx)
	if !supervisorDeclared(os.Getenv) && (processPathErr != nil || processPath == "") {
		logWarn("api", "restart unavailable. Could not locate the running executable.")
		return
	}
	api.SetRestartFunc(triggerRestart)
	logInfo("api", "restart enabled")
}

// startAuthPoolServices reports a missing auth pool and otherwise starts
// the control-pool services on it.
func startAuthPoolServices(authPool *pgxpool.Pool) {
	// Fail loudly (not silently) when there is no usable auth pool.
	// Without it, registerAuthRoutes is skipped and every /api/* path
	// 401s with no /auth/login to recover — a bricked dashboard that
	// otherwise looks healthy in the logs (LIVE-01/04).
	if authPool == nil {
		logError("api",
			"AUTH DISABLED: no connected database available for session "+
				"storage — dashboard login and all authenticated API "+
				"endpoints are unavailable. Ensure at least one configured "+
				"database is reachable (or configure a meta-database), then "+
				"restart.")
	}

	if authPool != nil {
		// Election first: the leader-only loops below read its result.
		startFleetLearning(shutdownCtx, authPool, fleetMgr)
		if retiredFleetReport(cfg) {
			logWarn("review", "review.triage_model and review.fleet_deep_max are retired. "+
				"No monthly model report runs. On-demand reviews remain available.")
		}
		startAgentGovernance(shutdownCtx, authPool, fleetMgr)
		startGitopsReconciler(shutdownCtx, authPool, fleetMgr) // cli-02a, after election
		startApprovalPRs(shutdownCtx, authPool, fleetMgr)      // cli-02b, after election
		startCloneReaper(shutdownCtx, cfg, fleetMgr, globalMetaState)
		startCommandDrillReaper(shutdownCtx, cfg, fleetMgr, globalMetaState)
		startAgentGate(cfg, fleetMgr, globalMetaState, agentEnvSvc)
		// After the gate: a pass shortens the cadence when D7 needs a drill.
		startRestoreDrills(shutdownCtx, cfg, fleetMgr, globalMetaState)
		setReviewDrillPools(cfg, fleetMgr, globalMetaState)
		startAuditJobs(shutdownCtx, authPool, fleetMgr)
		startAgentKill(shutdownCtx, cfg, fleetMgr, globalMetaState)
		startDecommissionReport(shutdownCtx, authPool, cfg.ConfigPath)
		startAgentCoreStartup(shutdownCtx, authPool, cfg)
		startApprovalCardLoop(shutdownCtx, authPool, fleetMgr)
		startSpecialistOutbound(shutdownCtx)
	}
}

// Databricks Apps terminates TLS at its proxy and forwards H2C to the app.
// Leave the standard Go protocol defaults intact for other deployments.
func apiHTTPProtocols() *http.Protocols {
	if os.Getenv("DATABRICKS_APP_PORT") == "" {
		return nil
	}
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true)
	protocols.SetUnencryptedHTTP2(true)
	return protocols
}

func retiredFleetReport(c *config.Config) bool {
	return c != nil && (c.Review.TriageModel != "" || c.IsExplicit("review.fleet_deep_max") ||
		c.IsExplicit("review.triage_model"))
}
