//go:build cgo

package agentask

import pg "github.com/pganalyze/pg_query_go/v18"

// Read only the fields that can be reconstructed without expressions or
// arbitrary clauses. Refuse syntax we cannot preserve.
func Parse(sql string) (Index, error) {
	tree, err := pg.Parse(sql, pg.ParseDefault)
	if err != nil || len(tree.GetStmts()) != 1 {
		return Index{}, invalid("Give one CREATE INDEX statement.")
	}
	n := tree.GetStmts()[0].GetStmt().GetIndexStmt()
	if n == nil || n.GetRelation().GetCatalogname() != "" || n.GetUnique() ||
		n.GetAccessMethod() != "btree" || n.GetWhereClause() != nil || n.GetTableSpace() != "" ||
		len(n.GetOptions()) > 0 || len(n.GetIndexIncludingParams()) > 0 ||
		len(n.GetIndexParams()) == 0 || len(n.GetIndexParams()) > 32 || !n.GetRelation().GetInh() {
		return Index{}, invalid("Choose a plain non-unique B-tree index or use an app migration.")
	}
	out := Index{Schema: n.GetRelation().GetSchemaname(), Table: n.GetRelation().GetRelname()}
	for _, param := range n.GetIndexParams() {
		k := param.GetIndexElem()
		if k.GetName() == "" || k.GetExpr() != nil || len(k.GetCollation()) > 0 || len(k.GetOpclass()) > 0 ||
			k.GetOrdering() != pg.SortByDir_SORTBY_DEFAULT || k.GetNullsOrdering() != pg.SortByNulls_SORTBY_NULLS_DEFAULT {
			return Index{}, invalid("Use column names without functions, ordering or expressions.")
		}
		out.Columns = append(out.Columns, k.GetName())
	}
	return out, nil
}
