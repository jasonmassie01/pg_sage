//go:build cgo

package validation

import (
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v18"
)

// Parse accepts one schema-qualified VALIDATE, without ONLY, IF EXISTS,
// inheritance markers, sibling commands or extra statements. The scanner
// checks the original names before the parser can silently truncate them.
func Parse(sql string) (Target, bool) {
	if len(sql) > 100000 || strings.IndexByte(sql, 0) >= 0 {
		return Target{}, false
	}
	scanned, err := pg_query.Scan(sql)
	if err != nil {
		return Target{}, false
	}
	tokens := scanned.GetTokens()
	if len(tokens) == 9 && tokens[8].GetToken() == pg_query.Token_ASCII_59 {
		tokens = tokens[:8]
	}
	if len(tokens) != 8 {
		return Target{}, false
	}
	for _, index := range []int{2, 4, 7} {
		tok := tokens[index]
		word := sql[tok.GetStart():tok.GetEnd()]
		if !simpleName.MatchString(strings.TrimSuffix(strings.TrimPrefix(word, `"`), `"`)) {
			return Target{}, false
		}
	}
	tree, err := pg_query.Parse(sql, pg_query.ParseDefault)
	if err != nil || len(tree.GetStmts()) != 1 {
		return Target{}, false
	}
	stmt := tree.GetStmts()[0].GetStmt().GetAlterTableStmt()
	if stmt.GetObjtype() != pg_query.ObjectType_OBJECT_TABLE || len(stmt.GetCmds()) != 1 ||
		stmt.GetMissingOk() {
		return Target{}, false
	}
	rv := stmt.GetRelation()
	cmd := stmt.GetCmds()[0].GetAlterTableCmd()
	if cmd.GetSubtype() != pg_query.AlterTableType_AT_ValidateConstraint ||
		rv.GetCatalogname() != "" || !rv.GetInh() {
		return Target{}, false
	}
	t := Target{rv.GetSchemaname(), rv.GetRelname(), cmd.GetName()}
	if !t.valid() {
		return Target{}, false
	}
	return t, true
}
