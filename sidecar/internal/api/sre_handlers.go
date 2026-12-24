package api

import (
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/earned"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/sre"
)

// Sage SRE investigation routes (AI-SRE-SPEC §9, Codex §6). Reads are
// open to every signed-in role; export, pinning, start, stop and resume
// need an operator (CHECK-25). {db} is the fleet database name; every
// lookup is scoped to that database's bound identity, so an id of another
// database is not found (CHECK-09/26). Nothing here executes anything.

const sreInvestigationsPath = "/api/v1/databases/{db}/investigations"

// fleetInvestigationLimit bounds each database's page in the fleet list.
const fleetInvestigationLimit = 100

// registerSRERoutes registers the fleet and per-database SRE routes; rt
// supplies the autonomy ledgers, the workload pack keys (with pool) and
// where restore drill rows live (drill-01d).
func registerSRERoutes(mux *http.ServeMux, mgr *fleet.DatabaseManager, cfg *config.Config,
	pool *pgxpool.Pool, rt RuntimeDeps) {
	drills := drillReads{cfg: cfg, results: rt.RestoreDrillResults, start: rt.RestoreTest}
	routeAggregate(mux, "GET /api/v1/investigations", gateViewer, mgr,
		aggregateHandler(fleetInvestigationsHandler))
	registerFleetRecoverabilityRoute(mux, mgr, drills)
	perDB := perDatabaseSREMux(mgr, autonomyRegistry(rt.Autonomy), cfg,
		workloadPackKeys(rt, pool), drills, rt.ConfigController)
	// check_pressure (guard-01a) takes a read-scope API token from pool's
	// store outside a Databricks App, as migration lint does.
	registerPressureRoutes(perDB, mgr, lintTokenStore(mcpTokenStore(pool)),
		rt.DatabricksAppAuth)
	// Backfill jobs (guard-01b) take an operator token with the propose
	// scope to register, by the plan routes' pattern.
	registerPressureJobRoutes(perDB, mgr, lintTokenStore(mcpTokenStore(pool)),
		rt.DatabricksAppAuth)
	// The per-database routes go through their own mux behind one
	// catch-all per method: "{db}/investigations" and the fleet-mode
	// "managed/{id}" routes overlap with neither more specific, which
	// ServeMux refuses at registration. The managed routes stay more
	// specific than the catch-all and keep their paths. The bare
	// "{db}" patterns stop ServeMux redirecting "/databases/x" to the
	// catch-all's "/databases/x/"; the inner mux answers them 404.
	for _, method := range []string{"GET", "POST", "PUT", "DELETE"} {
		mount(mux, method+" /api/v1/databases/{db}", perDB, perDB)
		mount(mux, method+" /api/v1/databases/{db}/{rest...}", perDB, perDB)
	}
}

func perDatabaseSREMux(mgr *fleet.DatabaseManager, ledgers *earned.Registry,
	cfg *config.Config, packKeys WorkloadPackKeys, drills drillReads,
	controller *config.ConfigController) *http.ServeMux {
	base := sreInvestigationsPath
	mux := http.NewServeMux()
	route(mux, "GET "+base, gateViewer, investigationListHandler(mgr))
	route(mux, "GET "+base+"/{id}", gateViewer, investigationDetailHandler(mgr))
	route(mux, "GET "+base+"/{id}/events", gateViewer, investigationEventsHandler(mgr))
	route(mux, "GET "+base+"/{id}/evidence/{evidence}", gateViewer,
		investigationEvidenceHandler(mgr))
	route(mux, "GET "+base+"/{id}/export", gateOperator, investigationExportHandler(mgr))
	routeDB(mux, "POST "+base+"/{id}/pin", gateOperator, pathDB,
		investigationPinHandler(mgr, true))
	routeDB(mux, "POST "+base+"/{id}/unpin", gateOperator, pathDB,
		investigationPinHandler(mgr, false))
	routeDB(mux, "POST "+base, gateOperator, pathDB, investigationStartHandler(mgr))
	routeDB(mux, "POST "+base+"/{id}/stop", gateOperator, pathDB,
		investigationTransitionHandler(mgr, false))
	routeDB(mux, "POST "+base+"/{id}/resume", gateOperator, pathDB,
		investigationTransitionHandler(mgr, true))
	registerSREActionRoutes(mux, mgr)
	registerSREMaintenanceRoutes(mux, mgr)
	registerRunbookRoutes(mux, mgr, ledgers)
	registerReplayCaseRoute(mux, mgr)
	registerTranscriptRoute(mux, mgr)
	registerWorkloadPackRoutes(mux, mgr, cfg, packKeys)
	route(mux, "POST /api/v1/databases/{db}/copies/retire", gateAdmin, retireCopyHandler(mgr))
	registerRestoreDrillRoutes(mux, mgr, drills) // drill-01d
	route(mux, "GET "+permissionPath, gateViewer, permissionHandler(mgr))
	route(mux, "PUT "+permissionPath, gateAdmin, permissionHandler(mgr))
	route(mux, "GET "+answersPath, gateOperator, changeAnswers(mgr))
	routeDB(mux, "DELETE "+answersPath+"/{id}", gateOperator, pathDB, changeAnswers(mgr))
	registerCheckupRoutes(mux, mgr, drills)
	registerReviewRoutes(mux, mgr, controller) // review-01a
	registerReviewGateRoutes(mux, mgr, cfg)    // review-05a
	registerUpgradeBriefRoutes(mux, mgr, cfg)  // drill-02a
	return mux
}

// sreErrorResponse writes a canonical error code with its status.
func sreErrorResponse(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, sre.ErrNotFound):
		denyCode(w, "investigation not found", "not_found", http.StatusNotFound)
	case errors.Is(err, sre.ErrInvalidRequest):
		denyCode(w, err.Error(), "invalid_request", http.StatusBadRequest)
	case errors.Is(err, sre.ErrMetadataUnavailable):
		denyCode(w, "investigation store unavailable", "metadata_unavailable",
			http.StatusServiceUnavailable)
	default:
		internalError(w, r, "sre investigations", err)
	}
}

// investigationService resolves {db} to its investigator.
func investigationService(
	w http.ResponseWriter, mgr *fleet.DatabaseManager, name string,
) (*sre.Service, bool) {
	if name == "" || name == "all" || validateDatabaseParam(name) != nil {
		denyCode(w, "invalid database name", "invalid_request", http.StatusBadRequest)
		return nil, false
	}
	var inst *fleet.DatabaseInstance
	if mgr != nil {
		inst = mgr.GetInstance(name)
	}
	if inst == nil {
		denyCode(w, "database not found", "not_found", http.StatusNotFound)
		return nil, false
	}
	if inst.Investigations == nil {
		denyCode(w, "investigations unavailable for this database",
			"metadata_unavailable", http.StatusServiceUnavailable)
		return nil, false
	}
	return inst.Investigations, true
}

// listFilter reads cursor, limit and case_id. One case_id pages that
// case's investigations; two or more (at most sre.MaxListCaseIDs) ask for
// the newest investigation of each, in one page. The filter is checked
// here because the fleet list reports a failing database as unavailable.
func listFilter(r *http.Request) (sre.ListFilter, error) {
	q := r.URL.Query()
	f := sre.ListFilter{Cursor: q.Get("cursor")}
	switch ids := q["case_id"]; len(ids) {
	case 0:
	case 1:
		f.CaseID = ids[0]
	default:
		f.CaseIDs = ids
	}
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			return f, fmt.Errorf("%w: limit must be a positive integer",
				sre.ErrInvalidRequest)
		}
		f.Limit = n
	}
	return f, f.Check()
}

func investigationListHandler(mgr *fleet.DatabaseManager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		svc, ok := investigationService(w, mgr, r.PathValue("db"))
		if !ok {
			return
		}
		f, err := listFilter(r)
		if err != nil {
			sreErrorResponse(w, r, err)
			return
		}
		page, err := svc.List(r.Context(), f)
		if err != nil {
			sreErrorResponse(w, r, err)
			return
		}
		jsonResponse(w, map[string]any{"database": svc.Name(), "items": page.Items,
			"next_cursor": page.NextCursor})
	}
}

func investigationDetailHandler(mgr *fleet.DatabaseManager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		svc, ok := investigationService(w, mgr, r.PathValue("db"))
		if !ok {
			return
		}
		d, err := svc.Detail(r.Context(), sre.UUID(r.PathValue("id")))
		if err != nil {
			sreErrorResponse(w, r, err)
			return
		}
		jsonResponse(w, d)
	}
}

func investigationEventsHandler(mgr *fleet.DatabaseManager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		svc, ok := investigationService(w, mgr, r.PathValue("db"))
		if !ok {
			return
		}
		events, verified, err := svc.Events(r.Context(), sre.UUID(r.PathValue("id")))
		if err != nil {
			sreErrorResponse(w, r, err)
			return
		}
		jsonResponse(w, map[string]any{"events": events, "chain_verified": verified})
	}
}

func investigationEvidenceHandler(mgr *fleet.DatabaseManager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		svc, ok := investigationService(w, mgr, r.PathValue("db"))
		if !ok {
			return
		}
		ev, err := svc.EvidenceItem(r.Context(), sre.UUID(r.PathValue("id")),
			sre.UUID(r.PathValue("evidence")))
		if err != nil {
			sreErrorResponse(w, r, err)
			return
		}
		jsonResponse(w, ev)
	}
}

func investigationExportHandler(mgr *fleet.DatabaseManager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		svc, ok := investigationService(w, mgr, r.PathValue("db"))
		if !ok {
			return
		}
		id := sre.UUID(r.PathValue("id"))
		switch r.URL.Query().Get("format") {
		case "", "json":
			doc, err := svc.Export(r.Context(), id)
			if err != nil {
				sreErrorResponse(w, r, err)
				return
			}
			w.Header().Set("Content-Disposition", fmt.Sprintf(
				`attachment; filename="investigation-%s.json"`, doc.Investigation.ID))
			jsonResponse(w, doc)
		case "markdown":
			md, err := svc.ExportMarkdown(r.Context(), id)
			if err != nil {
				sreErrorResponse(w, r, err)
				return
			}
			w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
			_, _ = w.Write([]byte(md))
		default:
			denyCode(w, "format must be json or markdown", "invalid_request",
				http.StatusBadRequest)
		}
	}
}

func investigationPinHandler(mgr *fleet.DatabaseManager, pinned bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		svc, ok := investigationService(w, mgr, r.PathValue("db"))
		if !ok {
			return
		}
		actor := fmt.Sprintf("user:%d", UserFromContext(r.Context()).ID)
		inv, err := svc.SetPinned(r.Context(), sre.UUID(r.PathValue("id")), pinned, actor)
		if err != nil {
			sreErrorResponse(w, r, err)
			return
		}
		jsonResponse(w, inv)
	}
}

// fleetInvestigationsHandler lists the latest investigations of one or
// every database, each tagged with its database, for the Cases panel.
// A database whose investigator cannot be read is named in unavailable.
func fleetInvestigationsHandler(mgr *fleet.DatabaseManager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		database, ok := readDatabaseParam(w, r)
		if !ok || rejectUnknownDatabase(w, mgr, database) {
			return
		}
		f, err := listFilter(r)
		if err != nil {
			sreErrorResponse(w, r, err)
			return
		}
		if f.Limit == 0 {
			f.Limit = fleetInvestigationLimit
		}
		services, unavailable := investigationServices(mgr, database)
		items, failed, err := sre.ListAcross(r.Context(), services, f)
		if err != nil {
			sreErrorResponse(w, r, err)
			return
		}
		jsonResponse(w, map[string]any{"database": responseDatabaseName(database),
			"items": items, "unavailable": append(unavailable, failed...)})
	}
}

// investigationServices returns the selected databases' investigators and
// the names of those without one.
func investigationServices(mgr *fleet.DatabaseManager,
	database string) ([]*sre.Service, []string) {
	if mgr == nil {
		return nil, []string{}
	}
	var instances []*fleet.DatabaseInstance
	if database != "" && database != "all" {
		instances = []*fleet.DatabaseInstance{mgr.GetInstance(database)}
	} else {
		for _, inst := range mgr.Instances() {
			instances = append(instances, inst)
		}
	}
	sort.Slice(instances, func(i, j int) bool { return instances[i].Name < instances[j].Name })
	services, missing := []*sre.Service{}, []string{}
	for _, inst := range instances {
		if inst.Investigations == nil {
			missing = append(missing, inst.Name)
			continue
		}
		services = append(services, inst.Investigations)
	}
	return services, missing
}
