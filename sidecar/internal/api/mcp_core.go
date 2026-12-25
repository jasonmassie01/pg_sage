package api

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/card"
	"github.com/pg-sage/sidecar/internal/cases"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/mcp"
)

func visibleCore(r mcp.CoreRead, name string) bool {
	return (r.Databases == nil || slices.Contains(r.Databases, name)) &&
		(r.Database == "" || r.Database == name)
}

// MCPCoreReader projects the same cards as Home. Filter before reading a pool
// so unavailable databases, counts and truncation cannot reveal another tenant.
func MCPCoreReader(mgr *fleet.DatabaseManager) mcp.CoreReader {
	return func(ctx context.Context, r mcp.CoreRead) (any, error) {
		if mgr == nil {
			return nil, errNoDatabasePool
		}
		if r.Operation == "get_status" {
			var rows []fleet.DatabaseStatus
			for _, row := range mgr.FleetStatus().Databases {
				if visibleCore(r, row.Name) {
					rows = append(rows, row)
				}
			}
			return homeOverview(rows, "all"), nil
		}
		if r.Operation == "get_issue" || r.Operation == "source_finding" {
			return coreDetail(ctx, mgr, r)
		}
		selected := poolsForDatabaseSelection(mgr, r.Database)
		selected = slices.DeleteFunc(selected, func(p namedPool) bool { return !visibleCore(r, p.name) })
		report := coreCaseReport(ctx, mgr, r, selected)
		view := coreIssues(report.Cases, r)
		view.NotChecked = report.Unavailable
		view.More = view.More || len(report.Truncated) > 0
		return view, nil
	}
}

type coreIssuePage struct {
	Issues     []card.Card        `json:"issues"`
	More       bool               `json:"more"`
	NotChecked []casesUnavailable `json:"not_checked"`
}

func coreIssues(rows []cases.Case, r mcp.CoreRead) coreIssuePage {
	view := coreIssuePage{Issues: []card.Card{}}
	for _, row := range rankedIssues(rows) {
		if !visibleCore(r, row.DatabaseName) || (r.State == "closed") != (row.State != cases.StateOpen) {
			continue
		}
		c := issueCard(row)
		c.Buttons = nil
		if r.Table != "" && c.Object != r.Table && !strings.HasSuffix(c.Object, "."+r.Table) {
			continue
		}
		if r.Urgency != "" && string(c.Urgency) != r.Urgency {
			continue
		}
		if len(view.Issues) >= r.Limit {
			view.More = true
			break
		}
		view.Issues = append(view.Issues, c)
	}
	return view
}

func coreDetail(ctx context.Context, mgr *fleet.DatabaseManager, r mcp.CoreRead) (any, error) {
	if r.Database == "" || !visibleCore(r, r.Database) {
		return nil, mcp.ErrIssueMissing
	}
	db := namedPool{name: r.Database, pool: mgr.PoolForDatabase(r.Database)}
	if db.pool == nil {
		return nil, errNoDatabasePool
	}
	q := url.Values{"id": {r.IssueID}}
	if id, err := strconv.ParseInt(r.IssueID, 10, 64); err == nil && id > 0 {
		q = url.Values{"finding": {r.IssueID}}
	}
	row, ok, err := readIssue(ctx, mgr, db, q)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !ok) {
		return nil, mcp.ErrIssueMissing
	}
	if err != nil {
		return nil, err
	}
	if r.Operation == "source_finding" {
		id, found := caseFindingID(row)
		if !found || row.DatabaseName != r.Database || mgr.PoolForDatabase(r.Database) != db.pool {
			return nil, mcp.ErrIssueMissing
		}
		return int64(id), nil
	}
	c := issueCard(row)
	c.Buttons = nil
	missing := []string{}
	if row.ActionsUnavailable {
		missing = append(missing, "change history")
	}
	evidence := []map[string]string{}
	for _, e := range row.Evidence {
		evidence = append(evidence, map[string]string{"type": e.Type, "query_id": e.QueryID})
	}
	return struct {
		Card     card.Card           `json:"card"`
		Evidence []map[string]string `json:"evidence"`
		Missing  []string            `json:"not_checked"`
		Reason   string              `json:"why_no_change"`
	}{c, evidence, missing, c.Todo}, nil
}

func coreCaseReport(ctx context.Context, mgr *fleet.DatabaseManager, r mcp.CoreRead,
	selected []namedPool) casesReport {
	results := make([]databaseCases, len(selected))
	errs := make([]error, len(selected))
	slots := make(chan struct{}, casesMaxConcurrentDatabases)
	var wg sync.WaitGroup
	for i, sel := range selected {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			if r.State == "closed" {
				results[i], errs[i] = coreHistory(ctx, sel)
				return
			}
			results[i], errs[i] = readDatabaseWithDeadline(ctx, mgr, sel)
		}()
	}
	wg.Wait()
	report := mergeDatabaseCases(selected, results, errs)
	for name, inst := range mgr.Instances() {
		if inst != nil && inst.Pool == nil && visibleCore(r, name) {
			report.Unavailable = append(report.Unavailable, casesUnavailable{name, caseErrorConnection})
		}
	}
	return report
}

func coreHistory(ctx context.Context, sel namedPool) (databaseCases, error) {
	ctx, cancel := context.WithTimeout(ctx, casesDatabaseTimeout)
	defer cancel()
	f := fleet.FindingFilters{Status: "resolved", Limit: caseFindingsCap, Sort: "severity", Order: "desc",
		Source: findingSourceFrom(ctx)}
	page, err := queryFindingsPage(ctx, sel.pool, f, listPage{Limit: f.Limit}, sel.name, false)
	if err != nil {
		return databaseCases{}, err
	}
	rows, next := mergePage(page.rows, listPage{Limit: f.Limit}, true, f.Sort, f.Order)
	items, _ := projectFindingRows(rows)
	for i := range items {
		items[i].State = cases.StateResolved
	}
	return databaseCases{cases: items, truncated: casesTruncation{Findings: next != ""}}, nil
}
