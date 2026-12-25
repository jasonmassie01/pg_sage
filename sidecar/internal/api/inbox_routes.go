package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/earned"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/inbox"
	"github.com/pg-sage/sidecar/internal/mcp"
)

// The inbox (ux-01a): GET /api/v1/inbox lists every decision waiting on a
// person across the databases the caller may read (?database=, ?kinds=,
// ?limit=, ?attention=true); GET /api/v1/inbox/count answers the counts only. Both are
// read-only: an item is decided on its own page (Href), through its own
// route. A source that could not be read is named in errors and the total
// is then a lower bound. Viewers see the items with actionable=false.

const inboxPath = "/api/v1/inbox"

func registerInboxRoutes(mux *http.ServeMux, mgr *fleet.DatabaseManager,
	ledgers *earned.Registry) {
	for _, countOnly := range []bool{false, true} {
		pattern := "GET " + inboxPath
		if countOnly {
			pattern += "/count"
		}
		routeAggregate(mux, pattern, gateViewer, mgr, func(m *fleet.DatabaseManager) http.Handler {
			return inboxHandler(m, mgr, ledgers, countOnly)
		})
	}
}

// inboxQuery is a validated ?database=&kinds=&limit=.
type inboxQuery struct {
	database  string
	kinds     []inbox.Kind
	limit     int
	attention bool
	extra     []inbox.Source
}

func parseInboxQuery(w http.ResponseWriter, r *http.Request) (inboxQuery, bool) {
	q := r.URL.Query()
	db, ok := readDatabaseParam(w, r)
	if !ok {
		return inboxQuery{}, false
	}
	kinds, err := inbox.ParseKinds(q.Get("kinds"))
	if err != nil {
		deny(w, err.Error(), http.StatusBadRequest)
		return inboxQuery{}, false
	}
	limit := inbox.DefaultLimit
	if raw, set := q["limit"]; set {
		n, err := strconv.Atoi(raw[0])
		if err != nil || n < 1 || n > inbox.MaxLimit {
			deny(w, fmt.Sprintf("limit must be an integer from 1 to %d",
				inbox.MaxLimit), http.StatusBadRequest)
			return inboxQuery{}, false
		}
		limit = n
	}
	if raw, set := q["attention"]; set &&
		(len(raw) != 1 || raw[0] != "true" && raw[0] != "false") {
		deny(w, "attention must be true or false", http.StatusBadRequest)
		return inboxQuery{}, false
	}
	return inboxQuery{database: oneDatabase(db), kinds: kinds, limit: limit,
		attention: q.Get("attention") == "true"}, true
}

func inboxHandler(mgr, current *fleet.DatabaseManager, ledgers *earned.Registry,
	countOnly bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q, ok := parseInboxQuery(w, r)
		if !ok || rejectUnknownDatabase(w, mgr, q.database) {
			return
		}
		_, scoped := visibleDatabasesFrom(r.Context())
		all := !scoped && q.database == ""
		if q.attention && mgr != nil {
			q.extra = inbox.AttentionSources(mgr, current)
			if all {
				if src := observeAttentionSource(r.Context(), mgr); src != nil {
					q.extra = append(q.extra, src)
				}
			}
		}
		res := listInbox(r.Context(), mgr, ledgers, q, inboxDatabases(mgr, nil), all)
		if all && !q.attention { // opt-in work can vary by caller role
			inbox.ObserveItems(res) // the whole fleet, every kind: the gauge
		}
		markActionable(r, res.Items)
		if countOnly {
			jsonResponse(w, map[string]any{"total": res.Total,
				"counts_by_kind": res.CountsByKind, "lower_bound": res.LowerBound,
				"errors": res.Errors})
			return
		}
		if mgr != nil && r.Header.Get("X-Sage-Surface") == "cli" {
			scope := q.database
			if scope == "" {
				scope = "all"
			}
			home := homeOverview(mgr.FleetStatus().Databases, scope)
			jsonResponse(w, struct {
				inbox.Result
				Sentence string `json:"home_sentence"`
				State    string `json:"home_state"`
			}{res, home.Sentence, home.State})
			return
		}
		jsonResponse(w, res)
	}
}

// markActionable sets each item's actionable from the caller's role on the
// item's own database: a database grant can lower an operator to viewer on
// one database, where the decision route answers 403. A grant store that
// cannot be read leaves every item not actionable (fail closed).
func markActionable(r *http.Request, items []inbox.Item) {
	user := UserFromContext(r.Context())
	if user == nil {
		return
	}
	roleOn := func(string) string { return user.Role }
	if a := databaseAuthzFrom(r.Context()); a != nil && user.Role != auth.RoleAdmin {
		grants, err := a.grants.UserDatabaseGrants(r.Context(), user.ID)
		if err != nil {
			slog.Error("database grant check failed; no inbox item is actionable",
				"user_id", user.ID, "error", err)
			return
		}
		roleOn = func(db string) string {
			return auth.EffectiveDatabaseRole(user.Role, grants, db)
		}
	}
	for i := range items {
		items[i].Actionable = items[i].Recovery == nil && items[i].Attention == nil &&
			inbox.CanDecide(items[i].Kind, roleOn(items[i].Database))
	}
}

// inboxDatabases is the fleet's database names, kept to allowed when it is
// not nil (an MCP principal restricted to some databases).
func inboxDatabases(mgr *fleet.DatabaseManager, allowed []string) []string {
	if mgr == nil {
		return []string{}
	}
	keep := map[string]bool{}
	for _, name := range allowed {
		keep[name] = true
	}
	names := []string{}
	for _, inst := range sortedFleetInstances(mgr) {
		if allowed == nil || keep[inst.Name] {
			names = append(names, inst.Name)
		}
	}
	return names
}

// listInbox lists q over names (or over q.database alone); all means the
// caller may read every database, observe-only members included, whose
// census advice (fleetpol-03) is listed fleet-wide.
func listInbox(ctx context.Context, mgr *fleet.DatabaseManager, ledgers *earned.Registry,
	q inboxQuery, names []string, all bool) inbox.Result {
	if q.database != "" {
		names = []string{q.database}
	}
	var in inbox.Instances
	if mgr != nil {
		in = mgr
	}
	svc := &inbox.Service{Sources: inbox.FleetSources(in, ledgers), Attention: q.extra}
	if q.attention {
		svc.Sources[inbox.KindAdvice] = inbox.MonitoredCensus(in)
	}
	return svc.List(ctx, inbox.Request{Databases: names, Kinds: q.kinds, Limit: q.limit,
		AllDatabases: all && q.database == ""})
}

// InboxMCP serves get_inbox from the same read as GET /api/v1/inbox. An
// agent never decides from it: every item is actionable=false.
func InboxMCP(mgr *fleet.DatabaseManager, ledgers *earned.Registry) mcp.InboxBackend {
	return inboxMCP{mgr: mgr, ledgers: ledgers}
}

type inboxMCP struct {
	mgr     *fleet.DatabaseManager
	ledgers *earned.Registry
}

func (b inboxMCP) Inbox(ctx context.Context, req mcp.InboxRequest) (any, error) {
	kinds, err := inbox.KindsOf(req.Kinds)
	if err != nil {
		return nil, err
	}
	names := inboxDatabases(b.mgr, req.Databases)
	if req.Database != "" && !contains(names, req.Database) {
		return nil, mcp.ErrInboxDatabaseNotFound
	}
	limit := req.Limit
	if limit == 0 {
		limit = inbox.DefaultLimit
	}
	q := inboxQuery{database: req.Database, kinds: kinds, limit: limit, attention: req.Attention}
	visible := b.mgr
	if q.attention {
		if b.mgr == nil {
			return nil, mcp.ErrProductionDependencyUnavailable
		}
		if len(names) == 0 {
			// Even an empty ReadView shares the fleet census. Do not call
			// that source when no monitored database is visible.
			return listInbox(ctx, nil, nil, q, names, false), nil
		}
		// Freeze this call's monitored membership. The live manager only
		// checks that a member wasn't removed or replaced during the read.
		allowed := make(map[string]bool, len(names))
		for _, name := range names {
			if req.Database == "" || req.Database == name {
				allowed[name] = true
			}
		}
		visible = b.mgr.ReadView(allowed)
		q.extra = inbox.AttentionSources(visible, b.mgr)
	}
	return listInbox(ctx, visible, b.ledgers, q, names, req.Databases == nil), nil
}

func contains(names []string, name string) bool {
	for _, n := range names {
		if n == name {
			return true
		}
	}
	return false
}
