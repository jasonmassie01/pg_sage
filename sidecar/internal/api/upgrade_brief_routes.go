package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/cloudtel"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/cost"
	"github.com/pg-sage/sidecar/internal/facts"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/upgradecheck"
)

// GET /api/v1/databases/{db}/upgrade-brief/history?view=handoff&method=
// lists the current major's saved steps. A revision selects the original
// instructions. A separate path keeps old servers from building a plan
// when the client intended only to read history.
//
// GET /api/v1/databases/{db}/upgrade-brief?target_major=&method=
// &target_database= (drill-02a) builds the database's upgrade brief from
// one read-only readiness run and stores it in the database's sage schema
// only when it changed (delta-only), so stored_at is the brief's age.
// target_major defaults to the newest community major. Any signed-in role
// with read access to the database may call it; the upgrade itself stays
// with the operator. It is served by the per-database mux
// (perDatabaseSREMux), whose catch-all keeps "{db}/upgrade-brief" from
// overlapping the fleet-mode "managed/{id}" routes.

const upgradeBriefPath = "/api/v1/databases/{db}/upgrade-brief"
const upgradeHistoryPath = upgradeBriefPath + "/history"

type upgradeBriefDeps struct {
	pool     func(database string) (*pgxpool.Pool, error)
	member   func(name string) (*pgxpool.Pool, error)
	provider func(database string) string
	// options are the database's slot consumers and extended-support rate.
	options func(ctx context.Context, database string,
		pool *pgxpool.Pool) upgradecheck.BriefOptions
	build func(context.Context, *pgxpool.Pool, upgradecheck.Target,
		upgradecheck.BriefOptions) (upgradecheck.Brief, error)
	store func(context.Context, *pgxpool.Pool, upgradecheck.Brief) (upgradecheck.StoredBrief,
		error)
	slots chan struct{}
}

// upgradeBriefView is a brief as served: the stored row it matches, or
// why it could not be stored (the brief is still returned).
type upgradeBriefView struct {
	upgradecheck.Brief
	RequestedDatabase  string    `json:"requested_database"`
	NewestMajor        int       `json:"newest_major"`
	CommunityMajor     int       `json:"community_major"`
	NewestOfferedMajor int       `json:"newest_offered_major,omitempty"`
	BriefID            int64     `json:"brief_id"`
	Stored             bool      `json:"stored"`
	StoredAt           time.Time `json:"stored_at"`
	StoreError         string    `json:"store_error,omitempty"`
}

func registerUpgradeBriefRoutes(mux *http.ServeMux, mgr *fleet.DatabaseManager,
	cfg *config.Config) {
	up := newUpgradeReadinessDeps(mgr, cfg)
	deps := upgradeBriefDeps{pool: up.pool, member: up.member, provider: up.provider,
		options: func(ctx context.Context, database string,
			pool *pgxpool.Pool) upgradecheck.BriefOptions {
			return upgradeBriefOptions(ctx, cfg, database, pool)
		},
		build: upgradecheck.BuildBrief, store: upgradecheck.StoreBrief,
		slots: make(chan struct{}, upgradeReadinessSlots)}
	handler := upgradeBriefHandler(deps)
	route(mux, "GET "+upgradeBriefPath, gateViewer, handler)
	route(mux, "GET "+upgradeHistoryPath, gateViewer, handler)
}

// UpgradeBriefMCP serves MCP upgrade_readiness with brief: true on
// database: the brief from one read-only run (run carries the target
// member), stored when it changed, as the API route does.
func UpgradeBriefMCP(ctx context.Context, cfg *config.Config, database string,
	pool *pgxpool.Pool, target upgradecheck.Target, run upgradecheck.Options) (any, error) {
	opts := upgradeBriefOptions(ctx, cfg, database, pool)
	opts.Options = run
	d := upgradeBriefDeps{build: upgradecheck.BuildBrief, store: upgradecheck.StoreBrief}
	view, err := d.view(ctx, pool, database, target, opts)
	if err != nil {
		return nil, err
	}
	return view, nil
}

// upgradeBriefOptions are database's confirmed slot consumers (read from
// its facts) and its operator extended-support rate (cost.rates).
func upgradeBriefOptions(ctx context.Context, cfg *config.Config, database string,
	pool *pgxpool.Pool) upgradecheck.BriefOptions {
	var out upgradecheck.BriefOptions
	out.SlotConsumers, out.SlotConsumersErr = slotConsumers(ctx, pool)
	if cfg == nil {
		return out
	}
	config.RLockForHotReload()
	rates := cost.NewConfigRates(cfg.Cost)
	config.RUnlockForHotReload()
	resource := ""
	if rt := cloudtel.Lookup(database); rt != nil {
		resource = rt.Resource()
	}
	if r, ok := rates.Rates(resource, database); ok && r.HasExtendedSupport {
		out.Rate = &upgradecheck.ExtendedSupportRate{PerVCPUHour: r.ExtendedSupportPerVCPUHour,
			VCPUs: r.VCPUs, Currency: r.Currency, AsOf: r.AsOf.Format(time.DateOnly)}
	}
	return out
}

// slotConsumers are the confirmed slot_consumer facts, subject to
// consumer.
func slotConsumers(ctx context.Context, pool *pgxpool.Pool) (map[string]string, error) {
	confirmed, err := facts.NewStore(pool).Confirmed(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, f := range confirmed {
		if f.Type == facts.TypeSlotConsumer && f.Kind == facts.KindSlot {
			out[f.Subject] = f.Value["consumer"]
		}
	}
	return out, nil
}

// parseUpgradeBrief reads the path and query; target_major is optional.
func parseUpgradeBrief(r *http.Request) (upgradeReadinessQuery, error) {
	q, err := upgradeQuery(r)
	if err != nil {
		return upgradeReadinessQuery{}, err
	}
	out := upgradeReadinessQuery{database: r.PathValue("db"),
		targetDatabase: q.Get("target_database")}
	if out.database == "" || out.database == "all" ||
		validateDatabaseParam(out.database) != nil {
		return out, fmt.Errorf("invalid database name %q", out.database)
	}
	if err := validateDatabaseParam(out.targetDatabase); err != nil {
		return out, fmt.Errorf("target_database: %w", err)
	}
	out.target = upgradecheck.Target{Method: q.Get("method")}.Normalized()
	check := out.target
	check.Major = upgradecheck.DefaultTargetMajor(0)
	if raw := q.Get("target_major"); q.Has("target_major") {
		major, err := strconv.Atoi(raw)
		if err != nil {
			return out, fmt.Errorf("%w: target_major must be an integer major such as "+
				"18", upgradecheck.ErrInvalidTarget)
		}
		out.target.Major, check.Major = major, major
	}
	return out, check.ValidateStatic()
}

func upgradeBriefHandler(d upgradeBriefDeps) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		req, err := parseUpgradeBrief(r)
		if err != nil {
			deny(w, err.Error(), http.StatusBadRequest)
			return
		}
		saved, err := parseSavedView(r)
		if err != nil {
			deny(w, err.Error(), http.StatusBadRequest)
			return
		}
		if visible, scoped := visibleDatabasesFrom(r.Context()); scoped &&
			!allowNamedRead(w, req.targetDatabase, visible) {
			return
		}
		pool, err := d.pool(req.database)
		if err != nil {
			deny(w, err.Error(), lintDatabaseStatus(err))
			return
		}
		req.target.Provider = d.provider(req.database)
		var member *pgxpool.Pool
		if req.targetDatabase != "" {
			if member, err = d.member(req.targetDatabase); err != nil {
				deny(w, err.Error(), targetDatabaseStatus(err))
				return
			}
		}
		select {
		case d.slots <- struct{}{}:
			defer func() { <-d.slots }()
		case <-r.Context().Done():
			deny(w, "upgrade brief: request ended while waiting for a slot",
				http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), upgradeReadinessBudget)
		defer cancel()
		if saved.enabled {
			saved.respond(ctx, w, pool, req)
			return
		}
		d.live(ctx, w, req, pool, member)
	})
}

func (d upgradeBriefDeps) live(ctx context.Context, w http.ResponseWriter,
	req upgradeReadinessQuery, pool, member *pgxpool.Pool) {
	// The facts read counts against the slot and the budget, like the run.
	opts := d.options(ctx, req.database, pool)
	opts.TargetDB, opts.TargetDatabase = member, req.targetDatabase
	if member != nil {
		opts.TargetProvider = d.provider(req.targetDatabase)
	}
	view, err := d.view(ctx, pool, req.database, req.target, opts)
	if err != nil {
		writeUpgradeReadiness(w, upgradecheck.Report{}, err)
		return
	}
	writeJSONStatus(w, http.StatusOK, view)
}

// view shows the current version when the server meets or exceeds the offered ceiling.
// Explicit requests must still move forward. Do not store an empty plan.
func (d upgradeBriefDeps) view(ctx context.Context, pool *pgxpool.Pool, database string,
	target upgradecheck.Target, opts upgradecheck.BriefOptions) (upgradeBriefView, error) {
	brief, err := d.build(ctx, pool, target, opts)
	var view upgradeBriefView
	var current *upgradecheck.AtTargetError
	switch {
	case err == nil:
		view = storeUpgradeBrief(ctx, d.store, pool, brief)
	case target.Major == 0 && opts.TargetDatabase == "" && errors.As(err, &current):
		if current == nil || !errors.Is(current.Unwrap(), upgradecheck.ErrInvalidTarget) {
			return upgradeBriefView{}, errors.New("missing target validation result")
		}
		view.Database = current.Database
		view.Provider = target.Provider
		view.Source = current.Version
		view.Target = current.Version
	default:
		return upgradeBriefView{}, err
	}
	view.RequestedDatabase = database
	view.CommunityMajor = upgradecheck.DefaultTargetMajor(0)
	view.NewestOfferedMajor = max(opts.NewestOfferedMajor, 0)
	view.NewestMajor = upgradecheck.DefaultTargetMajor(view.NewestOfferedMajor)
	return view, nil
}

// storeUpgradeBrief stores brief when it changed; a failed store still
// serves the brief, with the reason.
func storeUpgradeBrief(ctx context.Context, store func(context.Context, *pgxpool.Pool,
	upgradecheck.Brief) (upgradecheck.StoredBrief, error), pool *pgxpool.Pool,
	brief upgradecheck.Brief) upgradeBriefView {
	view := upgradeBriefView{Brief: brief}
	got, err := store(ctx, pool, brief)
	if err != nil {
		view.StoreError = err.Error()
		return view
	}
	view.BriefID, view.Stored, view.StoredAt = got.ID, got.Stored, got.BuiltAt
	return view
}
