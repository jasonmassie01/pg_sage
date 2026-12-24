package api

import (
	"context"
	"net/http"
	"net/url"

	"github.com/pg-sage/sidecar/internal/agentguard/broker"
)

// ActivityGap names a database whose evidence could not be read. No SQL, DSNs or
// backend errors are sent to the operator.
type ActivityGap struct {
	Database string `json:"database"`
	Reason   string `json:"reason"`
}

// ActivityReport is an explicit opt-in to partial fleet results. Legacy clients
// still get a failed request if a database read fails.
type ActivityReport struct {
	Items []broker.Activity
	Gaps  []ActivityGap
}

type activityReporter interface {
	AgentActivityReport(context.Context, broker.ActivityRequest) (ActivityReport, error)
}

func (h agentActivityHandler) read(ctx context.Context, db string, req broker.ActivityRequest,
	partial bool) (ActivityReport, error) {
	if partial {
		reader, ok := h.reader.(activityReporter)
		if !ok {
			return ActivityReport{}, broker.ErrUnavailable
		}
		return reader.AgentActivityReport(ctx, req)
	}
	items, err := h.reader.AgentActivity(ctx, req.PrincipalID, db, req)
	return ActivityReport{Items: items}, err
}

func (p ActivityReport) valid(database string) bool {
	seen := make(map[string]bool, len(p.Items)+len(p.Gaps))
	for _, item := range p.Items {
		name := item.Database
		if name == "" || seen[name] || database != "" && database != name {
			return false
		}
		seen[name] = true
	}
	for _, gap := range p.Gaps {
		if gap.Database == "" || seen[gap.Database] ||
			(gap.Reason != "unavailable" && gap.Reason != "unbound") {
			return false
		}
		seen[gap.Database] = true
	}
	return true
}

func (p ActivityReport) respond(w http.ResponseWriter, req broker.ActivityRequest, partial bool) {
	if p.Items == nil {
		p.Items = []broker.Activity{}
	}
	body := map[string]any{"principal_id": req.PrincipalID, "items": p.Items,
		"from": req.From.UTC(), "to": req.To.UTC()}
	if partial {
		if p.Gaps == nil {
			p.Gaps = []ActivityGap{}
		}
		body["gaps"] = p.Gaps
	}
	jsonResponse(w, body)
}

func activityParams(raw string) (url.Values, string) {
	q, err := url.ParseQuery(raw)
	if err != nil {
		return nil, "invalid activity parameters"
	}
	for k, v := range q {
		switch k {
		case "database", "limit", "from", "to", "cursor", "partial":
			if len(v) != 1 || v[0] == "" {
				return nil, "supply one nonempty value per activity parameter"
			}
		default:
			return nil, "unknown activity parameter"
		}
	}
	if q.Has("cursor") && !q.Has("database") {
		return nil, "a cursor requires one database"
	}
	if q.Has("partial") && (q.Get("partial") != "1" || q.Has("database")) {
		return nil, "partial=1 is for fleet activity only"
	}
	return q, ""
}
