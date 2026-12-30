//go:build cgo

package migration

import (
	"strings"

	pg "github.com/pganalyze/pg_query_go/v18"
)

// Only accept a top-level DO SELECT. The native grammar then checks the
// conflict target, optional predicate and RETURNING list as one statement.
// No generated text is retained or sent to a database.
func (m astMapper) conflictSelect(tokens reviewCursor) ([]DDLClassification, bool) {
	depth := 0
	for i, t := range tokens {
		switch t.raw {
		case "(":
			depth++
		case ")":
			depth--
		}
		if depth < 0 {
			return nil, false
		}
		if depth != 0 || !strings.EqualFold(t.raw, "do") {
			continue
		}
		c := tokens[i+1:]
		if !c.take("SELECT") {
			// DO can also be a projection alias in the source SELECT.
			continue
		}
		lock, ok := selectLock(&c)
		if !ok || (c.peek() != "WHERE" && c.peek() != "RETURNING") {
			return nil, false
		}
		return m.checkSelect(t.start, c, lock)
	}
	return nil, false
}

func selectLock(c *reviewCursor) (string, bool) {
	if !c.take("FOR") {
		return "", true
	}
	switch {
	case c.take("UPDATE"):
		return "FOR UPDATE", true
	case c.take("SHARE"):
		return "FOR SHARE", true
	case c.take("NO"):
		return "FOR NO KEY UPDATE", c.take("KEY") && c.take("UPDATE")
	case c.take("KEY"):
		return "FOR KEY SHARE", c.take("SHARE")
	}
	return "", false
}

func (m astMapper) checkSelect(start int, tail reviewCursor,
	lock string) ([]DDLClassification, bool) {
	// Both actions have the same optional WHERE and RETURNING productions.
	// Use a fixed placeholder assignment to validate their full boundaries.
	input := m.stmt[:start] + "DO UPDATE SET placeholder = 1 " + m.stmt[tail[0].start:]
	tree, err := parseStatement(input)
	if err != nil || len(tree.GetStmts()) != 1 {
		return nil, false
	}
	s := tree.GetStmts()[0].GetStmt().GetInsertStmt()
	clause := s.GetOnConflictClause()
	if s.GetRelation() == nil || s.GetWithClause() != nil || clause.GetInfer() == nil ||
		clause.GetAction() != pg.OnConflictAction_ONCONFLICT_UPDATE ||
		len(s.GetReturningClause().GetExprs()) == 0 || len(clause.GetTargetList()) != 1 ||
		(clause.GetWhereClause() != nil) != (tail.peek() == "WHERE") {
		return nil, false
	}
	c := m.rule("dml_conflict_select", s.GetRelation())
	if s.GetRelation().GetCatalogname() == "" {
		c.Description = readEffect(lock, clause.GetWhereClause() != nil)
		c.SafeAlternative = "Test both insert and conflict paths with concurrent writers"
	}
	return []DDLClassification{c}, true
}

func readEffect(lock string, filter bool) string {
	mode := lock
	if mode == "" {
		mode = "no explicit row lock"
	}
	text := "ON CONFLICT DO SELECT can insert a new row. On conflict, it requests " + mode + "."
	if !filter {
		return text
	}
	text += " WHERE can suppress the returned row"
	if lock != "" {
		text += " while the row stays locked"
	}
	return text + "."
}

func (m astMapper) copyJSON(c reviewCursor) ([]DDLClassification, bool) {
	// The old grammar reserves JSON as a keyword. Only replace a single
	// FORMAT value in the options after TO STDOUT. Retain the native tree.
	to := -1
	for i := 1; i < len(c)-1; i++ {
		if c[i:].peek() == "TO" && c[i+1:].peek() == "STDOUT" {
			to = i
		}
	}
	if to < 0 {
		return nil, false
	}
	for i := to + 2; i < len(c)-1; i++ {
		if c[i:].peek() != "FORMAT" || c[i+1:].peek() != "JSON" {
			continue
		}
		arg := c[i+1]
		tree, err := parseStatement(m.stmt[:arg.start] + "csv" + m.stmt[arg.end:])
		if err != nil || len(tree.GetStmts()) != 1 {
			return nil, false
		}
		s := tree.GetStmts()[0].GetStmt().GetCopyStmt()
		if s == nil || s.GetIsFrom() {
			return nil, false
		}
		return m.copyOperation(s, true)
	}
	return nil, false
}
