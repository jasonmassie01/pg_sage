package api

import (
	"context"
	"encoding/base64"
	"errors"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/card"
	"github.com/pg-sage/sidecar/internal/cases"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/urgency"
)

type issuesView struct {
	Sources     []SourceState              `json:"source_states"`
	Issues      []card.Card                `json:"issues"`
	Total       int                        `json:"total"`
	Next        string                     `json:"next,omitempty"`
	Unavailable []casesUnavailable         `json:"unavailable"`
	Truncated   map[string]casesTruncation `json:"truncated"`
	Capped      bool                       `json:"capped,omitempty"`
}

func issuesHandler(mgr *fleet.DatabaseManager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		q := r.URL.Query()
		if _, err := issuesLimit(q); err != nil {
			deny(w, err.Error(), http.StatusBadRequest)
			return
		}
		name, ok := casesDatabaseSelection(w, r, mgr)
		if !ok {
			return
		}
		source, ok := casesFindingSource(w, q)
		if !ok {
			return
		}
		report := emptyCasesReport()
		if mgr != nil {
			report = collectCases(withFindingSource(withReaderZone(r, mgr), source), mgr, name)
		}
		if rejectSingleDatabaseFailure(w, name, report) {
			return
		}
		view, err := issuesPage(report.Cases, q)
		if err != nil {
			deny(w, err.Error(), http.StatusConflict)
			return
		}
		view.Unavailable, view.Truncated = report.Unavailable, report.Truncated
		view.Sources = SourceStates(mgr, name, source, report.Unavailable...)
		jsonResponse(w, view)
	}
}

func issuesLimit(q url.Values) (int, error) {
	for _, key := range []string{"database", "q", "limit", "urgency", "after"} {
		if len(q[key]) > 1 {
			return 0, errors.New("give each filter once")
		}
	}
	switch q.Get("urgency") {
	case "", "now", "plan", "tidy", "note":
	default:
		return 0, errors.New("choose now, plan, tidy or note")
	}
	if s := q.Get("q"); !utf8.ValidString(s) || utf8.RuneCountInString(s) > 200 {
		return 0, errors.New("search text must be at most 200 characters")
	}
	if !q.Has("limit") {
		return 50, nil
	}
	n, err := strconv.Atoi(q.Get("limit"))
	if err != nil || n < 1 || n > 100 {
		return 0, errors.New("choose a page size from 1 to 100")
	}
	return n, nil
}

func issuesPage(rows []cases.Case, q url.Values) (issuesView, error) {
	view := issuesView{Issues: []card.Card{}}
	limit, err := issuesLimit(q)
	if err != nil {
		return view, err
	}
	after := q.Get("after")
	started := after == ""
	seen := make(map[string]bool)
	for _, row := range rankedIssues(rows) {
		id := row.DatabaseName + "\x00" + row.ID
		if seen[id] {
			continue
		}
		seen[id] = true
		if len(seen) > 5000 {
			view.Capped = true
			break
		}
		c := issueCard(row)
		if !matchesIssue(q, c, row.Title) {
			continue
		}
		view.Total++
		if !started {
			started = issueCursor(c) == after
			continue
		}
		if len(view.Issues) < limit {
			view.Issues = append(view.Issues, c)
		} else if view.Next == "" {
			view.Next = issueCursor(view.Issues[limit-1])
		}
	}
	if !started {
		return issuesView{}, errors.New("the list changed. Start again at the first page")
	}
	return view, nil
}

func rankedIssues(rows []cases.Case) []cases.Case {
	type ranked struct {
		index int
		item  urgency.Item
	}
	keys := make([]ranked, len(rows))
	for i, c := range rows {
		keys[i] = ranked{i, issueRank(c)}
	}
	slices.SortStableFunc(keys, func(a, b ranked) int { return urgency.Compare(a.item, b.item) })
	out := make([]cases.Case, len(rows))
	for i, k := range keys {
		out[i] = rows[k.index]
	}
	return out
}

func issueRank(c cases.Case) urgency.Item {
	_, _, d := issueParts(c)
	u := urgency.Item{Urgency: card.Priority(string(c.Severity), c.Urgency.LimitReached, d)}
	if text, ok := d["due_at"].(string); ok {
		if at, err := time.Parse(time.RFC3339, text); err == nil && !at.IsZero() {
			u.By = &at
		}
	}
	if u.Urgency == urgency.Plan && u.By == nil {
		u.Horizon = urgency.ThisWeek
		if d["horizon"] == urgency.ThisMonth {
			u.Horizon = urgency.ThisMonth
		}
	}
	ms, _ := d["saved_ms_per_day"].(float64)
	if ms > 0 && ms < float64(math.MaxInt64)/float64(time.Millisecond) {
		u.SavedPerDay = time.Duration(ms * float64(time.Millisecond))
	}
	return u
}

func issueCursor(c card.Card) string {
	return base64.RawURLEncoding.EncodeToString([]byte(c.Database + "\x00" + c.ID))
}

func matchesIssue(q url.Values, c card.Card, source string) bool {
	urgency := string(c.Urgency)
	if urgency == "" {
		urgency = "note"
	}
	if filter := q.Get("urgency"); filter != "" && filter != urgency {
		return false
	}
	s := strings.ToLower(q.Get("q"))
	if s == "" {
		return true
	}
	for _, text := range []string{source, c.Title, c.Object, c.Names, c.Database} {
		if strings.Contains(strings.ToLower(text), s) {
			return true
		}
	}
	return false
}

func issueHandler(mgr *fleet.DatabaseManager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		database, ok := readDatabaseParam(w, r)
		if !ok {
			return
		}
		q := r.URL.Query()
		if !validIssueQuery(q) {
			deny(w, "Choose one database and one issue.", http.StatusBadRequest)
			return
		}
		selected, valid := resolveSingleDatabaseRequestPool(mgr, database)
		if !valid || selected.pool == nil || selected.name != database {
			deny(w, "issue not found", http.StatusNotFound)
			return
		}
		ctx, cancel := context.WithTimeout(withReaderZone(r, mgr), casesDatabaseTimeout)
		defer cancel()
		row, found, err := readIssue(ctx, mgr, selected, q)
		switch {
		case err != nil && !errors.Is(err, pgx.ErrNoRows):
			deny(w, "Could not read this issue. Try again.", http.StatusServiceUnavailable)
		case !found || row.DatabaseName != database:
			deny(w, "issue not found", http.StatusNotFound)
		default:
			item := issueCard(row)
			jsonResponse(w, map[string]any{
				"card": item, "details": row, "agent_text": item.Database + "\n" +
					item.Title + "\n" + item.Effect + "\n" + item.Todo,
			})
		}
	}
}

func validIssueQuery(q url.Values) bool {
	if len(q["database"]) != 1 || q.Get("database") == "" || q.Get("database") == "all" ||
		len(q["id"])+len(q["finding"]) != 1 {
		return false
	}
	if q.Has("id") {
		return validCaseIdentity(q.Get("id"))
	}
	value, err := strconv.ParseUint(q.Get("finding"), 10, 63)
	return err == nil && value > 0
}

func readIssue(ctx context.Context, mgr *fleet.DatabaseManager, db namedPool,
	q url.Values) (cases.Case, bool, error) {
	if q.Has("id") {
		return lookupCase(ctx, mgr, db, q.Get("id"))
	}
	row, err := queryFindingByID(ctx, db.pool, q.Get("finding"))
	if err != nil {
		return cases.Case{}, false, err
	}
	if stringValue(row["category"]) == "agent_ask" {
		return cases.Case{}, false, nil
	}
	row["database_name"] = db.name
	items, ids := projectFindingRows([]map[string]any{row})
	if len(items) != 1 {
		return cases.Case{}, false, nil
	}
	enrichFindingCases(ctx, items, db, ids)
	if status := stringValue(row["status"]); status != "open" {
		items[0].State = cases.State(status)
		items[0].ActionCandidates = nil
	} else {
		enrichCasesActionPolicies(ctx, items, mgr.GetInstance(db.name))
	}
	return items[0], true, nil
}
