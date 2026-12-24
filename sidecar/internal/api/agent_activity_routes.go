package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"

	"github.com/pg-sage/sidecar/internal/agentguard"
	"github.com/pg-sage/sidecar/internal/agentguard/broker"
)

// Agent activity (spec §8.3, G1-10). GET /api/v1/agents/{id}/activity
// (operator) → per database: live sessions, the statements
// pg_stat_statements attributes to the agent's roles, its agent_query
// audit rows, and whether attribution is complete; when it may have been
// dropped the audit rows are the record. ?database narrows to one
// database (and pages its audit rows with cursor); from and to default to
// the last 24 hours. ?partial=1 asks for fleet gaps. No reader answers 503.

// AgentActivityReader reads a principal's activity.
type AgentActivityReader interface {
	AgentActivity(ctx context.Context, principalID, database string,
		req broker.ActivityRequest) ([]broker.Activity, error)
}

const defaultActivityLimit = 50

var principalIDPattern = regexp.MustCompile(`^agp_[a-z2-7]{20}$`)

func registerAgentActivityRoutes(mux *http.ServeMux, reader AgentActivityReader) {
	h := agentActivityHandler{reader: reader}
	route(mux, "GET /api/v1/agents/{id}/activity", gateOperator, http.HandlerFunc(h.get))
}

type agentActivityHandler struct{ reader AgentActivityReader }

func (h agentActivityHandler) get(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if h.reader == nil {
		denyCode(w, "Agent activity is unavailable. "+agentControlHelp,
			"unavailable", http.StatusServiceUnavailable)
		return
	}
	id := r.PathValue("id")
	q, problem := activityParams(r.URL.RawQuery)
	database, req, msg := parseActivityQuery(q, time.Now())
	if problem != "" {
		msg = problem
	}
	if !principalIDPattern.MatchString(id) {
		msg = "invalid agent id"
	}
	if msg != "" {
		denyCode(w, msg, "invalid_arguments", http.StatusUnprocessableEntity)
		return
	}
	req.PrincipalID = id
	partial := q.Has("partial")
	report, err := h.read(r.Context(), database, req, partial)
	if err != nil {
		writeAgentActivityError(w, err)
		return
	}
	if !report.valid(database) {
		writeAgentActivityError(w, broker.ErrUnavailable)
		return
	}
	report.respond(w, req, partial)
}

// parseActivityQuery reads ?database&from&to&limit&cursor; msg is the
// first problem, "" when valid.
func parseActivityQuery(q url.Values, now time.Time) (string, broker.ActivityRequest,
	string) {
	req := broker.ActivityRequest{From: now.Add(-24 * time.Hour), To: now,
		Limit: defaultActivityLimit, Cursor: q.Get("cursor")}
	database := q.Get("database")
	if database != "" && validateDatabaseParam(database) != nil {
		return "", req, "invalid database name"
	}
	for key, target := range map[string]*time.Time{"from": &req.From, "to": &req.To} {
		if v := q.Get(key); v != "" {
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				return "", req, key + " must be an RFC 3339 time"
			}
			*target = t
		}
	}
	// Match the microsecond bounds pgx sends to PostgreSQL on every page.
	req.From = req.From.Truncate(time.Microsecond)
	req.To = req.To.Truncate(time.Microsecond)
	if !req.From.Before(req.To) {
		return "", req, "from must be before to"
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > broker.MaxActivityLimit {
			return "", req, "limit must be 1-200"
		}
		req.Limit = n
	}
	return database, req, ""
}

func writeAgentActivityError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, agentguard.ErrNotFound):
		denyCode(w, "agent not found", "not_found", http.StatusNotFound)
	case errors.Is(err, broker.ErrUnknownDatabase):
		denyCode(w, "unknown database", "unknown_database", http.StatusNotFound)
	case errors.Is(err, broker.ErrInvalid):
		denyCode(w, err.Error(), "invalid_arguments", http.StatusUnprocessableEntity)
	case errors.Is(err, broker.ErrUnavailable):
		denyCode(w, "agent governance is unavailable", "unavailable",
			http.StatusServiceUnavailable)
	default:
		denyCode(w, "internal error", "internal_error", http.StatusInternalServerError)
	}
}
