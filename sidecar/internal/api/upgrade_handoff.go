package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strconv"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/upgradecheck"
)

// An explicit request for saved instructions must never reach BuildBrief or
// StoreBrief. Parse the raw query so malformed fields cannot silently disappear.
type savedView struct {
	enabled  bool
	revision int64
}

func parseSavedView(r *http.Request) (savedView, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return savedView{}, errors.New("invalid upgrade query")
	}
	switch path.Base(r.URL.Path) {
	case "upgrade-brief":
		if q.Has("view") || q.Has("revision") {
			return savedView{}, errors.New("use the history path for saved checklists")
		}
		return savedView{}, nil
	case "history":
		// Even an empty query here must not become a request for a new plan.
	default:
		return savedView{}, errors.New("unknown upgrade resource")
	}
	if q.Get("view") != "handoff" || q.Get("method") == "" {
		return savedView{}, errors.New("saved checklists require view=handoff and an upgrade method")
	}
	for name, values := range q {
		switch name {
		case "view", "method", "target_database", "revision":
			if len(values) != 1 || values[0] == "" {
				return savedView{}, fmt.Errorf("specify %s once with a value", name)
			}
		default:
			return savedView{}, errors.New("unexpected option for saved checklists")
		}
	}
	out := savedView{enabled: true}
	if q.Has("revision") {
		raw := q.Get("revision")
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 || strconv.FormatInt(id, 10) != raw {
			return savedView{}, errors.New("specify a positive decimal revision number")
		}
		out.revision = id
	}
	return out, nil
}

func (v savedView) respond(ctx context.Context, w http.ResponseWriter,
	pool *pgxpool.Pool, req upgradeReadinessQuery) {
	page, err := upgradecheck.ReadChecklists(ctx, pool, req.target.Method,
		req.targetDatabase, v.revision)
	switch {
	case errors.Is(err, upgradecheck.ErrMissingChecklist):
		deny(w, "That revision does not match this database, version and method.", http.StatusNotFound)
	case errors.Is(err, upgradecheck.ErrInvalidBrief):
		deny(w, "A saved plan is incomplete, inconsistent or too large. Use the offline copy.",
			http.StatusConflict)
	case err != nil:
		deny(w, "Could not read the saved checklists. Check the database and try again.",
			http.StatusServiceUnavailable)
	default:
		writeJSONStatus(w, http.StatusOK, struct {
			upgradecheck.SavedChecklists
			Requested string `json:"requested_database"`
		}{page, req.database})
	}
}
