package agenttools

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/optimizer"
	"github.com/pg-sage/sidecar/internal/sqlast"
)

// Bounds of a what-if request.
const (
	maxWhatIfQueries = 20
	maxDDLBytes      = 10000
)

// WhatIfRequest is one candidate index and the statements it should help.
type WhatIfRequest struct {
	DDL      string    `json:"ddl"`
	QueryIDs []QueryID `json:"query_ids"`
}

// WhatIfResult is HypoPG's estimate, judged with the optimizer's bar.
type WhatIfResult struct {
	Tested           bool          `json:"tested"`
	WhyNotTested     string        `json:"why_not_tested,omitempty"`
	PerQuery         []WhatIfQuery `json:"per_query"`
	AlreadyCoveredBy string        `json:"already_covered_by,omitempty"`
	Available        bool          `json:"available"`
	Verdict          string        `json:"verdict,omitempty"`
	Reason           string        `json:"reason,omitempty"`
	ImprovementPct   float64       `json:"improvement_pct"`
	SizeBytes        int64         `json:"size_bytes"`
	Measured         int           `json:"measured"`
	Failed           int           `json:"failed"`
	QueryIDs         []QueryID     `json:"query_ids"`
	Note             string        `json:"note,omitempty"`
}

var createIndexPattern = regexp.MustCompile(`(?is)^CREATE\s+(UNIQUE\s+)?INDEX\b`)

// WhatIfIndex plans the statements with and without a hypothetical index
// (HypoPG, session-local: nothing is built). Without HypoPG, or for an
// access method HypoPG cannot model, the result says so instead of failing.
func (t *Tools) WhatIfIndex(ctx context.Context, req WhatIfRequest) (WhatIfResult, error) {
	if err := t.ready(); err != nil {
		return WhatIfResult{}, err
	}
	ddl, err := indexDDL(req.DDL)
	if err != nil {
		return WhatIfResult{}, err
	}
	if (req.QueryIDs != nil && len(req.QueryIDs) == 0) || len(req.QueryIDs) > maxWhatIfQueries {
		return WhatIfResult{}, invalid("omit query_ids or name 1..%d queries", maxWhatIfQueries)
	}
	target, err := t.whatIfTarget(ctx, ddl)
	if err != nil {
		return WhatIfResult{}, err
	}
	hypo := optimizer.NewHypoPG(t.pool, t.opts.Log)
	res := WhatIfResult{Available: hypo.IsAvailable(ctx), QueryIDs: req.QueryIDs,
		AlreadyCoveredBy: target.coveredBy, PerQuery: []WhatIfQuery{}}
	if err := ctx.Err(); err != nil {
		return WhatIfResult{}, fmt.Errorf("what-if index: %w", err)
	}
	if reason := optimizer.HypoPGCannotModel(ddl); reason != "" {
		return res.untested(reason), nil
	}
	if !res.Available {
		return res.untested("HypoPG is unavailable here. Check the extension."), nil
	}
	var queries []optimizer.QueryInfo
	if req.QueryIDs != nil {
		queries, err = t.whatIfQueries(ctx, req.QueryIDs)
	} else if target.relation.Name == "" {
		return res.untested("Cannot resolve this table. Give query_ids and qualify the table."), nil
	} else {
		queries, err = t.sampleWhatIf(ctx, target)
		for _, q := range queries {
			res.QueryIDs = append(res.QueryIDs, QueryID(q.QueryID))
		}
	}
	if errors.Is(err, ErrUnavailable) {
		return res.untested("Enable pg_stat_statements to supply workload queries."), nil
	}
	if err != nil {
		return WhatIfResult{}, err
	}
	if len(queries) == 0 {
		return res.untested("No plannable match. Supply query_ids from top_queries."), nil
	}
	return t.compareWhatIf(ctx, hypo, res, ddl, queries)
}

func (t *Tools) compareWhatIf(ctx context.Context, hypo *optimizer.HypoPG, res WhatIfResult,
	ddl string, queries []optimizer.QueryInfo) (WhatIfResult, error) {
	measured, err := hypo.Validate(ctx, optimizer.Recommendation{DDL: ddl}, queries)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return WhatIfResult{}, fmt.Errorf("what-if index: %w", ctxErr)
	}
	if err != nil {
		t.opts.Log("WARN", "agenttools: what-if evaluation failed (%T)", err)
		return res.untested("HypoPG could not compare plans. Check planner access."), nil
	}
	return res.withMeasurements(measured), nil
}

// WhatIfQuery is a cost comparison, never an execution-time promise.
type WhatIfQuery struct {
	QueryID        QueryID `json:"query_id"`
	Tested         bool    `json:"tested"`
	Before         float64 `json:"before_cost,omitempty"`
	After          float64 `json:"after_cost,omitempty"`
	ImprovementPct float64 `json:"improvement_pct"`
}

func (res WhatIfResult) untested(reason string) WhatIfResult {
	res.WhyNotTested, res.Note, res.Reason = reason, reason, reason
	res.Verdict = optimizer.WhatIfUnverified
	return res
}

func (res WhatIfResult) withMeasurements(measured optimizer.WhatIfResult) WhatIfResult {
	res.Verdict, res.Reason = optimizer.WhatIfVerdict(measured, nil, config.DefaultOptHypoPGMinImprovePct)
	res.ImprovementPct, res.SizeBytes = measured.Improvement, measured.SizeBytes
	res.Measured, res.Failed = measured.Measured, measured.Failed
	for _, id := range res.QueryIDs {
		before, after, ok := measured.QueryCosts(int64(id))
		q := WhatIfQuery{QueryID: id, Tested: ok, Before: before, After: after}
		if ok {
			q.ImprovementPct = (before - after) / before * 100
		}
		res.PerQuery = append(res.PerQuery, q)
	}
	if measured.Measured == 0 {
		return res.untested(res.Reason)
	}
	res.Tested = true
	res.Note = "These are planner estimates. No index was built."
	return res
}

// indexDDL accepts exactly one CREATE [UNIQUE] INDEX statement and returns
// it without a trailing terminator.
func indexDDL(raw string) (string, error) {
	ddl := strings.TrimSpace(raw)
	if ddl == "" {
		return "", invalid("ddl is required")
	}
	if len(ddl) > maxDDLBytes {
		return "", invalid("ddl is longer than %d bytes", maxDDLBytes)
	}
	scan, err := sqlast.ScanSQL(ddl)
	if err != nil {
		return "", invalid("ddl: %v", err)
	}
	if scan.Statements != 1 {
		return "", invalid("ddl must be one statement, got %d", scan.Statements)
	}
	ddl = strings.TrimSpace(strings.TrimRight(ddl, "; \t\r\n"))
	if !createIndexPattern.MatchString(ddl) {
		return "", invalid("ddl must be one CREATE [UNIQUE] INDEX statement")
	}
	return ddl, nil
}

// whatIfQueries reads the named statements; every id must exist.
func (t *Tools) whatIfQueries(ctx context.Context, ids []QueryID,
) ([]optimizer.QueryInfo, error) {
	found, err := t.statementsByID(ctx, toInt64s(ids))
	if err != nil {
		return nil, err
	}
	out := make([]optimizer.QueryInfo, 0, len(ids))
	var missing []int64
	for _, id := range ids {
		s, ok := found[int64(id)]
		if !ok {
			missing = append(missing, int64(id))
			continue
		}
		out = append(out, optimizer.QueryInfo{QueryID: s.ID, Text: s.Text, Calls: s.Calls,
			MeanTimeMs: s.meanMs(), TotalTimeMs: s.TotalTimeMs})
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("%w: no pg_stat_statements entry for %v in this database",
			ErrNotFound, missing)
	}
	return out, nil
}
