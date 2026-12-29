package migration

import pg "github.com/pganalyze/pg_query_go/v18"

// A raw parse does not resolve types, function volatility or column names.
// For a new table, admit a small set of integer expressions whose operands
// are known from this declaration. Collect sources first so references to a
// later column work, while references to any generated column never do.
func generatedColumnsKnown(s *pg.CreateStmt) bool {
	sources := make(map[string]bool)
	var expressions []*pg.Node
	for _, item := range s.GetTableElts() {
		col := item.GetColumnDef()
		if col == nil {
			continue
		}
		name := col.GetColname()
		if _, exists := sources[name]; exists {
			return false
		}
		var generated *pg.Constraint
		var hasDefault bool
		for _, node := range col.GetConstraints() {
			c := node.GetConstraint()
			switch c.GetContype() {
			case pg.ConstrType_CONSTR_DEFAULT, pg.ConstrType_CONSTR_IDENTITY:
				hasDefault = true
			case pg.ConstrType_CONSTR_GENERATED:
				if generated != nil {
					return false
				}
				generated = c
			}
		}
		typ := typeText(col.GetTypeName())
		integer := typ == "int2" || typ == "int4" || typ == "int8"
		sources[name] = integer && generated == nil
		if generated != nil {
			if hasDefault || !integer && typ != "float4" && typ != "float8" {
				return false
			}
			expressions = append(expressions, generated.GetRawExpr())
		}
	}
	source := func(name string) bool { return sources[name] }
	for _, expr := range expressions {
		if !knownGeneration(expr, source) {
			return false
		}
	}
	return true
}

// The default-expression allowlist also permits stable functions, which
// cannot be used in generation expressions. Leave calls, casts, subqueries,
// compound expressions and unfamiliar operators for review.
func knownGeneration(expr *pg.Node, source func(string) bool) bool {
	column := func(n *pg.Node) bool {
		fields := n.GetColumnRef().GetFields()
		return len(fields) == 1 && source(fields[0].GetString_().GetSval())
	}
	if column(expr) || expr.GetAConst().GetIval() != nil {
		return true
	}
	op := expr.GetAExpr()
	if op.GetKind() != pg.A_Expr_Kind_AEXPR_OP || len(op.GetName()) != 1 {
		return false
	}
	switch op.GetName()[0].GetString_().GetSval() {
	case "+", "-", "*":
		a, b := op.GetLexpr(), op.GetRexpr()
		return column(a) && (column(b) || b.GetAConst().GetIval() != nil) ||
			column(b) && a.GetAConst().GetIval() != nil
	}
	return false
}
