package api

import (
	"cmp"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/llm"
)

// Home uses the same collector snapshots as the picker. It never opens a
// target connection or copies the unscoped manager into a per-user cache.
type homeSnapshot struct {
	*homeCards                // Populated only on the dedicated route, never the inventory poll.
	AIProblem  *llm.AIProblem `json:"ai_problem,omitempty"`
	State      string         `json:"state"`
	Sentence   string         `json:"sentence"`
	Databases  []homeStatus   `json:"databases"`
	Counts     map[string]int `json:"counts"`
	AsOf       time.Time      `json:"as_of"`
}

type homeStatus struct {
	Name     string     `json:"name"`
	State    string     `json:"state"`
	Sentence string     `json:"sentence"`
	Link     string     `json:"link"`
	Stopped  *bool      `json:"stopped"`
	Pending  int        `json:"pending_changes,omitempty"`
	Count    int        `json:"critical"`
	Seen     *time.Time `json:"last_check,omitempty"`
	priority int
}

func homeHandler(mgr *fleet.DatabaseManager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		if len(r.URL.Query()["database"]) > 1 {
			deny(w, "Choose one database.", http.StatusBadRequest)
			return
		}
		scope, ok := casesDatabaseSelection(w, r, mgr)
		if !ok {
			return
		}
		var rows []fleet.DatabaseStatus
		if mgr != nil {
			rows = mgr.FleetStatus().Databases
		}
		view := homeForRequest(r, rows, scope)
		if scope != "all" && len(view.Databases) == 0 {
			deny(w, "database not found", http.StatusNotFound)
			return
		}
		if mgr != nil && len(view.Databases) > 0 {
			readHomeIssues(r, mgr, scope, &view)
		} else {
			enrichHome(&view, emptyCasesReport(), true)
		}
		jsonResponse(w, view)
	}
}

func homeOverview(rows []fleet.DatabaseStatus, scope string) homeSnapshot {
	view := homeSnapshot{
		State: "no_data", Sentence: "No database is visible. Check setup or ask an admin.",
		Counts: map[string]int{}, AsOf: time.Now().UTC(), Databases: []homeStatus{},
	}
	for _, row := range rows {
		if scope != "all" && row.Name != scope {
			continue
		}
		item := homeDatabase(row)
		view.Databases = append(view.Databases, item)
		view.Counts[item.State]++
	}
	slices.SortStableFunc(view.Databases, func(a, b homeStatus) int {
		return cmp.Or(cmp.Compare(a.priority, b.priority), cmp.Compare(b.Count, a.Count),
			cmp.Compare(a.Name, b.Name))
	})
	if len(view.Databases) > 0 {
		lead := view.Databases[0]
		view.State, view.Sentence = lead.State, lead.Sentence
	}
	return view
}

func homeEvidence(row fleet.DatabaseStatus) homeStatus {
	name, status := row.Name, row.Status
	out := homeStatus{Name: name, Link: "#/issues?database=" + url.QueryEscape(name)}
	if !row.EmergencyStopUnknown {
		out.Stopped = &row.EmergencyStopped
	}
	if status != nil {
		if status.Connected && !status.Reach.Down {
			out.Pending = max(0, status.PendingChanges)
		}
		out.Count = max(0, status.FindingsCritical) + max(0, status.IncidentsCritical)
		if !status.CollectorLastRun.IsZero() {
			out.Seen = &status.CollectorLastRun
		}
	}
	return out
}

func homeDatabase(row fleet.DatabaseStatus) homeStatus {
	name, status := row.Name, row.Status
	out := homeEvidence(row)
	switch {
	case status == nil:
		return out.label(2, "cant_tell", "No data yet for "+name+".", "#/databases")
	case status.Reach.Down:
		note := status.Reach.Cause.Sentence(name) + " Since " + status.Reach.Since.UTC().Format("15:04 UTC") + "."
		return out.label(0, "cant_tell", note, "#/databases")
	case status.WriteProblem != "":
		out.Count = max(1, out.Count)
		return out.label(0, "act_now", status.WriteProblem, out.Link+"&source=incident")
	case status.CopyProblem != "":
		out.Count = max(1, out.Count)
		return out.label(0, "act_now", status.CopyProblem, out.Link+"&source=incident")
	case !status.Reach.Recovered.IsZero() && status.Reach.Open && out.Count == 0:
		return out.label(2, "cant_tell", name+" answers again. Checking for one minute.", "#/databases")
	case !status.Connected:
		return out.label(1, "unreachable", "pg_sage cannot reach "+name+".", "#/databases")
	case status.IncidentsCritical > 0:
		return out.label(0, "act_now", "Something is wrong now on "+name+".",
			out.Link+"&source=incident")
	case out.Count > 0:
		return out.label(0, "act_now", "Check urgent issues on "+name+".", out.Link)
	case out.Stopped == nil:
		return out.label(2, "cant_tell", "The stop switch for "+name+" could not be read.",
			"#/databases")
	case status.CollectionFreshness != "fresh" || status.AnalyzerLastRun.IsZero() ||
		status.IncidentsCritical < 0 || status.IncidentsWarning < 0 ||
		status.FindingsCritical < 0 || status.FindingsOpen < 0 || status.PendingChanges < 0:
		return out.label(2, "cant_tell", "Some checks on "+name+" are missing or out of date.",
			"#/databases")
	case row.EmergencyStopped:
		return out.label(3, "stopped", "Changes on "+name+" are stopped.", "#/databases")
	case status.FindingsOpen > 0 || status.IncidentsWarning > 0:
		return out.label(4, "issues", "There are open issues on "+name+".", out.Link)
	case out.Pending > 0:
		why := fmt.Sprintf("%d changes need your decision on %s.", out.Pending, name)
		if out.Pending == 1 {
			why = "One change needs your decision on " + name + "."
		}
		return out.label(4, "issues", why, "#/changes?database="+url.QueryEscape(name))
	default:
		// Backup coverage is separate.
		// Never issue a blanket all-clear based on an inventory snapshot.
		return out.label(5, "watching", "No open issues reported on "+name+".", out.Link)
	}
}

func (h homeStatus) label(rank int, state, sentence, link string) homeStatus {
	h.priority, h.State, h.Sentence, h.Link = rank, state, sentence, link
	return h
}
