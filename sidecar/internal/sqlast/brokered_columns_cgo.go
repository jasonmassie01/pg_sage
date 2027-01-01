//go:build cgo

package sqlast

import (
	pg_query "github.com/pganalyze/pg_query_go/v18"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// Join predicates and column aliases can refer to names outside ColumnRef.
// Collect all relation names, including aliases introduced by nested statements.
func (out *BrokeredRead) describeColumns(root *pg_query.Node) {
	relations, using := map[string]bool{}, map[string]bool{}
	walk(root.ProtoReflect(), func(m protoreflect.Message) bool {
		switch n := m.Interface().(type) {
		case *pg_query.JoinExpr:
			out.NaturalJoin = out.NaturalJoin || n.GetIsNatural()
			for _, col := range n.GetUsingClause() {
				using[col.GetString_().GetSval()] = true
			}
		case *pg_query.RangeVar:
			relations[n.GetRelname()] = true
		case *pg_query.Alias:
			relations[n.GetAliasname()] = true
			out.ColumnAliases = out.ColumnAliases || len(n.GetColnames()) > 0
		case *pg_query.CommonTableExpr:
			relations[n.GetCtename()] = true
			out.ColumnAliases = out.ColumnAliases || len(n.GetAliascolnames()) > 0
		case *pg_query.FuncCall:
			for _, arg := range n.GetArgs() {
				if hasWholeRowStar(arg) {
					out.WholeRowArgument = true
				}
			}
		}
		return true
	})
	out.UsingColumns = sortedNames(using)
	out.OutputRefs = outputNames(root.GetSelectStmt(), relations)
}

func hasWholeRowStar(arg *pg_query.Node) bool {
	fields := arg.GetColumnRef().GetFields()
	return len(fields) > 1 && fields[len(fields)-1].GetAStar() != nil
}

// A star can shift every subsequent field. Set operations, nested selects in
// expressions and whole rows must use the conservative relation-wide policy.
func outputNames(sel *pg_query.SelectStmt, relations map[string]bool) [][]string {
	if sel == nil || sel.GetOp() != pg_query.SetOperation_SETOP_NONE {
		return nil
	}
	var out [][]string
	for _, item := range sel.GetTargetList() {
		value := item.GetResTarget().GetVal()
		if value == nil {
			return nil
		}
		names := map[string]bool{}
		ok := walk(value.ProtoReflect(), func(m protoreflect.Message) bool {
			switch n := m.Interface().(type) {
			case *pg_query.SelectStmt:
				return false
			case *pg_query.ColumnRef:
				name := lastFieldName(n)
				if name == "" || (len(n.GetFields()) == 1 && relations[name]) {
					return false
				}
				names[name] = true
			}
			return true
		})
		if !ok {
			return nil
		}
		out = append(out, append([]string{}, sortedNames(names)...))
	}
	return out
}
