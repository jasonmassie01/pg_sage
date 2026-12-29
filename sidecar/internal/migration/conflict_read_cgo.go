//go:build cgo

package migration

import (
	"strings"

	pg "github.com/pganalyze/pg_query_go/v6"
)

// This adds advice only. Leave uncertain input on the original review path.
func reviewDataChanges(batch *Classification, version int) {
	major := serverMajor(version)
	if major < 17 || major > 19 || batch.Untokenizable || batch.Degraded {
		return
	}
	for i := range batch.Statements {
		st := &batch.Statements[i]
		if st.Status != StatementUnrecognized || len(st.Classifications) > 0 {
			continue
		}
		action, ok := copyInput(st.Statement, major)
		if !ok && major == 19 {
			action, ok = conflictRead(st.Statement)
		}
		if !ok {
			continue
		}
		st.Status = StatementKnown
		st.Classifications = []DDLClassification{action}
	}
}

// The general statement reader collapses whitespace in quoted names.
// Don't infer a different table name from that representation.
func conflictRead(stmt string) (DDLClassification, bool) {
	var empty DDLClassification
	if len(stmt) < 6 || !strings.EqualFold(stmt[:6], "insert") ||
		strings.ContainsAny(stmt, "\"\x00") {
		return empty, false
	}
	scan, err := pg.Scan(stmt)
	if err != nil {
		return empty, false
	}
	tokens := scan.GetTokens()
	if len(tokens) == 0 || tokens[0].GetToken() != pg.Token_INSERT {
		return empty, false
	}
	depth := 0
	for i, token := range tokens {
		switch token.GetToken() {
		case pg.Token_ASCII_40: // (
			depth++
		case pg.Token_ASCII_41: // )
			depth--
		case pg.Token_DO:
			if depth == 0 {
				lock, tail := selectRead(tokens[i+1:])
				// DO can also be a projection alias in the source SELECT.
				if tail != nil {
					return checkRead(stmt, int(token.GetStart()), lock, tail)
				}
			}
		}
		if depth < 0 {
			break
		}
	}
	return empty, false
}

// Only an action WHERE or RETURNING may follow the optional lock.
func selectRead(tokens []*pg.ScanToken) (string, *pg.ScanToken) {
	take := func(words ...pg.Token) bool {
		for i, word := range words {
			if i >= len(tokens) || tokens[i].GetToken() != word {
				return false
			}
		}
		tokens = tokens[len(words):]
		return true
	}
	if !take(pg.Token_SELECT) {
		return "", nil
	}
	var lock string
	if take(pg.Token_FOR) {
		switch {
		case take(pg.Token_UPDATE):
			lock = "FOR UPDATE"
		case take(pg.Token_SHARE):
			lock = "FOR SHARE"
		case take(pg.Token_KEY, pg.Token_SHARE):
			lock = "FOR KEY SHARE"
		case take(pg.Token_NO, pg.Token_KEY, pg.Token_UPDATE):
			lock = "FOR NO KEY UPDATE"
		default:
			return "", nil
		}
	}
	if len(tokens) > 0 {
		switch tokens[0].GetToken() {
		case pg.Token_WHERE, pg.Token_RETURNING:
			return lock, tokens[0]
		}
	}
	return "", nil
}

// Check the full conflict target, predicate and RETURNING list against
// the equivalent UPDATE grammar. Only the in-process parser sees this text.
func checkRead(stmt string, start int, lock string, tail *pg.ScanToken) (DDLClassification, bool) {
	var empty DDLClassification
	end := int(tail.GetStart())
	if start < 0 || end <= start || end >= len(stmt) {
		return empty, false
	}
	input := stmt[:start] + "DO UPDATE SET placeholder = 1 " + stmt[end:]
	tree, err := parseStatement(input)
	if err != nil || len(tree.GetStmts()) != 1 {
		return empty, false
	}
	s := tree.GetStmts()[0].GetStmt().GetInsertStmt()
	clause := s.GetOnConflictClause()
	filter := tail.GetToken() == pg.Token_WHERE
	if s.GetRelation() == nil || s.GetWithClause() != nil || clause.GetInfer() == nil ||
		s.GetRelation().GetCatalogname() != "" || len(s.GetReturningList()) == 0 ||
		clause.GetAction() != pg.OnConflictAction_ONCONFLICT_UPDATE ||
		len(clause.GetTargetList()) != 1 || (clause.GetWhereClause() != nil) != filter {
		return empty, false
	}
	m := astMapper{stmt: stmt, major: 19}
	c := m.rule("dml_conflict_select", s.GetRelation())
	c.Description += readEffect(lock, filter)
	return c, true
}

func readEffect(lock string, filter bool) string {
	mode := lock
	if mode == "" {
		mode = "no explicit row lock"
	}
	text := " On conflict, it requests " + mode + "."
	if !filter {
		return text
	}
	text += " WHERE can suppress the returned row"
	if lock != "" {
		text += " while the row stays locked"
	}
	return text + "."
}
