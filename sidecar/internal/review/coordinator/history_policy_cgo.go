//go:build cgo

package coordinator

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v18"

	"github.com/pg-sage/sidecar/internal/agentloop"
	"github.com/pg-sage/sidecar/internal/sqlast"
)

// The broker parses and fingerprints the statement. Compile its canonical
// tree into a smaller language of known fields and operators. Neither the
// submitted text nor its canonical form is passed to the server.
var historyTokens = regexp.MustCompile(`^[a-zA-Z0-9_.,()*=<> \n\t\r]+$`)

func parseHistorySQL(sql string) (historyQuery, error) {
	if len(sql) > 512 || !historyTokens.MatchString(sql) {
		return historyQuery{}, agentloop.ErrInvalidArgs
	}
	r, err := sqlast.InspectBrokeredRead(sql)
	if err != nil || len(r.Query.Relations) != 1 || r.Params != 0 {
		return historyQuery{}, agentloop.ErrInvalidArgs
	}
	tree, err := pg.Parse(r.Canonical, pg.ParseDefault)
	if err != nil || len(tree.GetStmts()) != 1 {
		return historyQuery{}, agentloop.ErrInvalidArgs
	}
	s := tree.GetStmts()[0].GetStmt().GetSelectStmt()
	q := historyQuery{canonical: r.Canonical, fingerprint: r.Fingerprint, limit: 8}
	if !q.source(s) || !q.project(s.TargetList) ||
		!q.filters(s.WhereClause) || !q.order(s.SortClause) {
		return historyQuery{}, agentloop.ErrInvalidArgs
	}
	return q, nil
}

func (q *historyQuery) source(s *pg.SelectStmt) bool {
	if s == nil || s.Op != pg.SetOperation_SETOP_NONE || len(s.FromClause) != 1 ||
		s.WithClause != nil || len(s.DistinctClause) > 0 || len(s.GroupClause) > 0 ||
		s.HavingClause != nil || len(s.WindowClause) > 0 || s.LimitOffset != nil ||
		s.LimitOption == pg.LimitOption_LIMIT_OPTION_WITH_TIES {
		return false
	}
	r := s.FromClause[0].GetRangeVar()
	if r == nil || r.Alias != nil || r.Schemaname != "" || r.Catalogname != "" || !r.Inh {
		return false
	}
	switch r.Relname {
	case "review_hourly":
		q.view = "review_hourly"
	case "review_coverage":
		q.view = "review_coverage"
	default:
		return false
	}
	if s.LimitCount != nil {
		limit := s.LimitCount.GetAConst().GetIval().GetIval()
		if limit < 1 || limit > 8 {
			return false
		}
		q.limit = int(limit)
	}
	return true
}

func (q *historyQuery) column(n *pg.Node) string {
	names := n.GetColumnRef().GetFields()
	if len(names) != 1 {
		return ""
	}
	col := names[0].GetString_().GetSval()
	if col == "hour" || col == "hours_ago" {
		return col
	}
	if q.view == "review_hourly" {
		switch col {
		case "calls", "exec_ms", "mean_ms", "reads", "temp_writes", "rows_returned":
			return col
		}
	} else {
		switch col {
		case "db_exec_ms", "sampled_exec_ms", "sampled_queryids", "snapshots", "epoch_breaks":
			return col
		}
	}
	return ""
}

func (q *historyQuery) project(targets []*pg.Node) bool {
	if len(targets) < 1 || len(targets) > 5 {
		return false
	}
	var fields []string
	for _, n := range targets {
		t := n.GetResTarget()
		if t == nil || t.Name != "" || len(t.Indirection) > 0 {
			return false
		}
		f := t.Val.GetFuncCall()
		field := q.column(t.Val)
		if f != nil {
			field = q.aggregateField(f)
		}
		if field == "" || slices.Contains(fields, field) ||
			(len(fields) > 0 && q.aggregate != (f != nil)) {
			return false
		}
		q.aggregate = f != nil
		fields = append(fields, field)
	}
	q.fields = strings.Join(fields, ", ")
	return true
}

func (q *historyQuery) aggregateField(f *pg.FuncCall) string {
	if len(f.Funcname) != 1 || f.AggFilter != nil || f.Over != nil || f.AggDistinct ||
		f.AggWithinGroup || f.FuncVariadic || len(f.AggOrder) > 0 {
		return ""
	}
	name := f.Funcname[0].GetString_().GetSval()
	if name == "count" && f.AggStar {
		return "count(*) AS count"
	}
	if len(f.Args) != 1 {
		return ""
	}
	col := q.column(f.Args[0])
	if col == "" || col == "hour" {
		return ""
	}
	switch name {
	case "sum", "avg", "min", "max":
		return name + "(" + col + ") AS " + name + "_" + col
	}
	return ""
}

func (q *historyQuery) filters(where *pg.Node) bool {
	if where == nil {
		return true
	}
	terms := []*pg.Node{where}
	if b := where.GetBoolExpr(); b != nil {
		if b.Boolop != pg.BoolExprType_AND_EXPR || len(b.Args) > 3 {
			return false
		}
		terms = b.Args
	}
	var clauses []string
	for _, n := range terms {
		e := n.GetAExpr()
		if e == nil || e.Kind != pg.A_Expr_Kind_AEXPR_OP || len(e.Name) != 1 {
			return false
		}
		col, op := q.column(e.Lexpr), e.Name[0].GetString_().GetSval()
		if col == "" || col == "hour" || !slices.Contains([]string{"=", "<", ">", "<=", ">=", "<>"}, op) {
			return false
		}
		v := e.Rexpr.GetAConst()
		raw := v.GetFval().GetFval()
		if i := v.GetIval(); i != nil {
			raw = strconv.Itoa(int(i.Ival))
		}
		if _, err := strconv.ParseFloat(raw, 64); err != nil || len(raw) > 20 {
			return false
		}
		q.args = append(q.args, raw)
		// $1 is the requested window. The history store appends the database id last.
		placeholder := "$" + strconv.Itoa(1+len(q.args))
		clauses = append(clauses, col+" "+op+" "+placeholder+"::text::numeric")
	}
	q.predicate = " WHERE " + strings.Join(clauses, " AND ")
	return true
}

func (q *historyQuery) order(nodes []*pg.Node) bool {
	if q.aggregate {
		return len(nodes) == 0
	}
	q.sort = " ORDER BY hours_ago"
	if len(nodes) == 0 {
		return true
	}
	s := nodes[0].GetSortBy()
	if len(nodes) > 1 || s == nil || s.SortbyNulls != pg.SortByNulls_SORTBY_NULLS_DEFAULT {
		return false
	}
	col := q.column(s.Node)
	if col == "" {
		return false
	}
	q.sort = " ORDER BY " + col
	switch s.SortbyDir {
	case pg.SortByDir_SORTBY_DEFAULT, pg.SortByDir_SORTBY_ASC:
	case pg.SortByDir_SORTBY_DESC:
		q.sort += " DESC"
	default:
		return false
	}
	if col != "hours_ago" {
		q.sort += ", hours_ago"
	}
	return true
}
