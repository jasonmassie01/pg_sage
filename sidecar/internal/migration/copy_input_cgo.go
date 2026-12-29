//go:build cgo

package migration

import (
	"strconv"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v6"
)

// A redacted literal could stand for a file, option value or program.
// Advise only on an unambiguous standard input and a complete option list.
func copyInput(stmt string, major int) (DDLClassification, bool) {
	var empty DDLClassification
	if len(stmt) < 4 || !strings.EqualFold(stmt[:4], "copy") ||
		strings.ContainsAny(stmt, "\"'\x00") {
		return empty, false
	}
	tree, err := parseStatement(stmt)
	if err != nil || len(tree.GetStmts()) != 1 {
		return empty, false
	}
	s := tree.GetStmts()[0].GetStmt().GetCopyStmt()
	if !s.GetIsFrom() || s.GetRelation() == nil || s.GetRelation().GetCatalogname() != "" ||
		s.GetQuery() != nil || s.GetIsProgram() || s.GetFilename() != "" || s.GetWhereClause() != nil {
		return empty, false
	}
	var opts copyOptions
	seen := make(map[string]bool)
	for _, node := range s.GetOptions() {
		d := node.GetDefElem()
		key := d.GetDefname()
		if seen[key] || !opts.take(key, d.GetArg(), major) {
			return empty, false
		}
		seen[key] = true
	}
	if opts.mode == "" || (opts.limit != 0 && opts.mode != "ignore") {
		return empty, false
	}
	m := astMapper{stmt: stmt, major: major}
	c := m.rule("copy_input", s.GetRelation())
	c.Description = opts.effect() + " " + c.Description
	return c, true
}

type copyOptions struct {
	mode   string
	silent bool
	limit  int64
}

func (o *copyOptions) take(key string, arg *pg.Node, major int) bool {
	value := arg.GetString_().GetSval()
	switch key {
	case "format":
		return value == "text" || value == "csv"
	case "on_error":
		o.mode = value
		return value == "ignore" || (major == 19 && value == "set_null")
	case "log_verbosity":
		o.silent = value == "silent"
		return value == "verbose" || (major >= 18 && o.silent)
	case "reject_limit":
		var ok bool
		o.limit, ok = copyLimit(arg)
		return major >= 18 && ok
	case "header":
		if n := arg.GetInteger(); n != nil {
			return n.GetIval() >= 0 && (major == 19 || n.GetIval() <= 1)
		}
		return arg == nil || arg.GetBoolean() != nil || value == "true" || value == "false"
	}
	return false
}

// The parser stores integers outside int32 as decimal text in a Float
// node. Parsing that text directly keeps every digit of a bigint limit.
func copyLimit(arg *pg.Node) (int64, bool) {
	if n := arg.GetInteger(); n != nil {
		return int64(n.GetIval()), n.GetIval() > 0
	}
	value, err := strconv.ParseInt(arg.GetFloat().GetFval(), 10, 64)
	return value, err == nil && value > 0
}

func (o copyOptions) effect() string {
	text := "ON_ERROR IGNORE can skip entire rows with conversion errors."
	if o.mode == "set_null" {
		text = "ON_ERROR SET_NULL can replace invalid fields with NULL and keep the row."
	}
	if o.silent {
		text += " LOG_VERBOSITY SILENT suppresses conversion notices."
	}
	if o.limit > 0 {
		n := strconv.FormatInt(o.limit, 10)
		end := " rows are rejected."
		if o.limit == 1 {
			end = " row is rejected."
		}
		text += " REJECT_LIMIT " + n + " aborts the load if more than " + n + end
	}
	return text
}
