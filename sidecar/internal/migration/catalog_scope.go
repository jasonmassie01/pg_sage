package migration

import (
	"regexp"

	"github.com/pg-sage/sidecar/internal/sqlident"
)

// Only use these tokens for scope and invalidation. The classifier is still
// responsible for accepting a statement. Quoted names remain single tokens,
// including embedded dots, spaces, doubled quotes and words such as IF.
type scriptTokens []string

var scriptToken = regexp.MustCompile(identRE + `|[^\s\v]`)

func scriptWords(stmt string) scriptTokens {
	words := scriptToken.FindAllString(stmt, -1)
	for i, w := range words {
		if w[0] != '"' {
			words[i] = sqlident.Unquote(w)
		}
	}
	return words
}

func (t *scriptTokens) take(want ...string) bool {
	if len(*t) < len(want) {
		return false
	}
	for i, w := range want {
		if (*t)[i] != w {
			return false
		}
	}
	*t = (*t)[len(want):]
	return true
}

func (t *scriptTokens) name() string {
	if len(*t) == 0 || t.take("u", "&") {
		return ""
	}
	w := (*t)[0]
	if w[0] != '"' && !isIdentByte(w[0]) {
		return ""
	}
	*t = (*t)[1:]
	return scriptIdentifier(w)
}

type scriptRelation struct {
	schema, table string
}

func (t *scriptTokens) relation() scriptRelation {
	var rel scriptRelation
	rel.table = t.name()
	if t.take(".") {
		rel.schema, rel.table = rel.table, t.name()
	}
	if t.take(".") {
		// Unsupported catalog-qualified spelling.
		return scriptRelation{}
	}
	return rel
}

type staleFacts uint8

const (
	staleColumns staleFacts = 1 << iota
	staleRows
	staleIndexes
	staleRelation = staleColumns | staleRows
)

// Savepoints retain a prefix of the slice. Once a statement is recorded, its
// deltas are immutable. A refresh keeps the last node so it can follow previous
// even if rollback reuses the slice. A blank component matches any such name.
type catalogDelta struct {
	scriptRelation
	column    string
	stale     staleFacts
	columns   map[string]string
	previous  *catalogDelta
	renamedTo string
	keepsKey  bool
}

func (d catalogDelta) matches(rel scriptRelation) bool {
	return (rel.schema == "" || d.schema == "" || d.schema == rel.schema) &&
		(rel.table == "" || d.table == "" || d.table == rel.table)
}

func (s waitState) changed(rel scriptRelation, column string) staleFacts {
	var stale staleFacts
	for _, change := range s.changes {
		if !change.matches(rel) {
			continue
		}
		if change.column != "" && column != "" && change.column != column {
			continue
		}
		stale |= change.stale
		if stale == staleRelation {
			break
		}
	}
	return stale
}

func (s waitState) lastChange() *catalogDelta {
	if len(s.changes) == 0 {
		return nil
	}
	return s.changes[len(s.changes)-1]
}

func (s *waitState) mark(rel scriptRelation, stale staleFacts) *catalogDelta {
	d := &catalogDelta{scriptRelation: rel, stale: stale, previous: s.lastChange()}
	s.changes = append(s.changes, d)
	return d
}

func (s *waitState) recordChanges(stmt string, t scriptTokens) {
	switch {
	case t.take("alter", "table"), t.take("alter", "materialized", "view"), t.take("alter", "view"):
		s.alterRelation(t, false)
	case t.take("alter", "index"):
		s.alterRelation(t, true)
	case t.take("alter", "schema"):
		t.take("if", "exists")
		s.mark(scriptRelation{schema: t.name()}, staleRelation)
		if t.take("rename", "to") {
			s.mark(scriptRelation{schema: t.name()}, staleRelation)
		}
	case t.take("create"):
		s.createRelation(t, false)
	case t.take("drop", "schema"):
		s.dropNames(stmt, t, true)
	case t.take("drop", "table"), t.take("drop", "materialized", "view"), t.take("drop", "view"),
		t.take("drop", "index"):
		s.dropNames(stmt, t, false)
	case t.take("truncate"):
		t.take("table")
		s.markRelations(t, staleRows)
	case t.take("insert", "into"), t.take("delete", "from"), t.take("update"),
		t.take("merge", "into"), t.take("refresh", "materialized", "view"):
		t.take("concurrently")
		t.take("only")
		s.mark(t.relation(), staleRows)
	case t.take("copy") && len(t) > 0 && t[0] != "(":
		rel := t.relation()
		for _, w := range t {
			if w == "from" {
				s.mark(rel, staleRows)
				break
			}
		}
	case t.take("call"), t.take("do"), t.take("execute"):
		s.mark(scriptRelation{}, staleRelation)
	case t.take("select"):
		s.queryChanges(t, false)
	case t.take("with"):
		s.queryChanges(t, true)
	}
}

// A Unicode escape can span multiple tokens. Read the entire parsed list so
// that a name in another schema cannot hide a later target after the comma.
func (s *waitState) dropNames(stmt string, t scriptTokens, schemas bool) {
	if t.containsClause("u", "&") || parserAvailable && t.containsClause(",") {
		tree, err := parseStatement(stmt)
		if err != nil || len(tree.GetStmts()) != 1 {
			s.mark(scriptRelation{}, staleRelation)
			return
		}
		for _, obj := range tree.GetStmts()[0].GetStmt().GetDropStmt().GetObjects() {
			if schemas {
				s.mark(scriptRelation{schema: obj.GetString_().GetSval()}, staleRelation)
			} else {
				schema, table := dropTarget(obj)
				s.mark(scriptRelation{schema, table}, staleRelation)
			}
		}
		return
	}
	t.take("concurrently")
	t.take("if", "exists")
	if !schemas {
		s.markRelations(t, staleRelation)
		return
	}
	for {
		s.mark(scriptRelation{schema: t.name()}, staleRelation)
		if !t.take(",") {
			return
		}
	}
}

func (s *waitState) markRelations(t scriptTokens, stale staleFacts) {
	for {
		t.take("only")
		s.mark(t.relation(), stale)
		t.take("*")
		if !t.take(",") {
			break
		}
	}
}

func (s *waitState) queryChanges(t scriptTokens, with bool) {
	for i, w := range t {
		switch w {
		case "into":
			s.createRelation(t[i+1:], true)
			return
		case "insert", "update", "delete", "merge":
			// A data-changing CTE can have multiple targets.
			if with {
				s.mark(scriptRelation{}, staleRows)
				return
			}
		}
	}
}

func (s *waitState) createRelation(t scriptTokens, selectInto bool) {
	t.take("or", "replace")
	t.take("local")
	t.take("global")
	temp := t.take("temp") || t.take("temporary")
	t.take("unlogged")
	t.take("unique")
	if t.take("index") {
		t.take("concurrently")
		conditional := t.take("if", "not", "exists")
		index := t.name()
		if t.take("on") {
			t.take("only")
			// A conditional build cannot replace an existing qualifying key.
			name := scriptRelation{t.relation().schema, index}
			s.mark(name, staleRelation).keepsKey = conditional
		}
		return
	}
	table := t.take("table")
	if table || t.take("materialized", "view") || t.take("view") || t.take("sequence") || selectInto {
		conditional := t.take("if", "not", "exists")
		rel := t.relation()
		if temp {
			rel.schema = "pg_temp"
		}
		d := s.mark(rel, staleRelation)
		if table && !conditional && !temp && !selectInto {
			d.columns = declaredColumns(t)
		}
	}
}

func (s *waitState) alterRelation(t scriptTokens, index bool) {
	t.take("if", "exists")
	t.take("only")
	t.take("(")
	rel := t.relation()
	t.take(")")
	t.take("*")
	switch {
	case rel.table == "":
		s.mark(scriptRelation{}, staleRelation)
	case t.take("rename", "to"):
		old := s.mark(rel, staleRelation)
		rel.table = t.name()
		next := s.mark(rel, staleRelation)
		if index && rel.table != "" && len(t) == 0 {
			old.renamedTo = rel.table
			next.keepsKey = true
		}
	case t.take("set", "schema"):
		// Moving a table also moves the indexes whose names we cannot
		// infer from this statement. Keep table evidence separate.
		s.mark(rel, staleRelation)
		s.mark(scriptRelation{schema: rel.schema}, staleIndexes)
		rel.schema = t.name()
		s.mark(rel, staleRelation)
		s.mark(scriptRelation{schema: rel.schema}, staleIndexes)
	case t.take("rename", "constraint"):
		// Constraint-backed indexes take their constraint's new name.
		s.mark(scriptRelation{rel.schema, t.name()}, staleIndexes)
		if t.take("to") {
			s.mark(scriptRelation{rel.schema, t.name()}, staleIndexes)
		}
		s.mark(rel, staleColumns)
	default:
		s.columnChanges(rel, t)
	}
}

// A mixed operation can change more than one column. Only top-level commas
// start another command. Leave an unfamiliar command conservative for this table.
func (s *waitState) columnChanges(rel scriptRelation, t scriptTokens) {
	depth := 0
	for i, w := range t {
		if i == 0 || depth == 0 && t[i-1] == "," {
			s.columnChange(rel, t[i:])
		}
		switch w {
		case "(":
			depth++
		case ")":
			depth--
		}
	}
}

func (s *waitState) columnChange(rel scriptRelation, t scriptTokens) {
	mark := func(name string) {
		s.mark(rel, staleColumns).column = name
	}
	switch {
	case t.take("rename"):
		t.take("column")
		mark(t.name())
		if t.take("to") {
			mark(t.name())
		}
	case t.take("add"), t.take("alter"), t.take("drop"):
		t.take("column")
		t.take("if", "not", "exists")
		t.take("if", "exists")
		mark(t.name())
	default:
		mark("")
	}
}
