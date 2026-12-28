package migration

import (
	"regexp"
	"strings"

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

func (t *scriptTokens) take(prefix string) bool {
	want := strings.Fields(prefix)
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
	if len(*t) == 0 {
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
	if t.take(".") || t.take("&") {
		// Unsupported catalog-qualified or Unicode escape spelling.
		return scriptRelation{}
	}
	return rel
}

type staleFacts uint8

const (
	staleColumns staleFacts = 1 << iota
	staleRows
	staleRelation = staleColumns | staleRows
)

// Changes are appended only after reading a statement. Transaction and savepoint
// snapshots retain the previous length. Rollback discards the suffix, including
// changes to both sides of a rename. A blank component can match any such name.
type catalogDelta struct {
	scriptRelation
	stale staleFacts
}

func (s waitState) changed(schema, table string) staleFacts {
	var stale staleFacts
	for _, change := range s.changes {
		if schema != "" && change.schema != "" && change.schema != schema {
			continue
		}
		if table != "" && change.table != "" && change.table != table {
			continue
		}
		stale |= change.stale
		if stale == staleRelation {
			break
		}
	}
	return stale
}

func (s *waitState) mark(rel scriptRelation, stale staleFacts) {
	s.changes = append(s.changes, catalogDelta{rel, stale})
}

func (s *waitState) recordChanges(stmt string) {
	t := scriptWords(stmt)
	switch {
	case t.take("alter table"), t.take("alter materialized view"), t.take("alter view"):
		s.alterRelation(t)
	case t.take("alter schema"), t.take("drop schema"):
		t.take("if exists")
		s.mark(scriptRelation{schema: t.name()}, staleRelation)
		if t.take("rename to") {
			s.mark(scriptRelation{schema: t.name()}, staleRelation)
		}
	case t.take("create"):
		s.createRelation(t)
	case t.take("drop table"), t.take("drop materialized view"), t.take("drop view"):
		t.take("if exists")
		s.markRelations(t, staleRelation)
	case t.take("truncate"):
		t.take("table")
		s.markRelations(t, staleRows)
	case t.take("insert into"), t.take("delete from"), t.take("update"),
		t.take("merge into"), t.take("refresh materialized view"):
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
	case opaqueCommand.MatchString(stmt):
		s.mark(scriptRelation{}, staleRelation)
	case t.take("with"):
		// A data-changing CTE can have multiple targets.
		for _, w := range t {
			if w == "insert" || w == "update" || w == "delete" || w == "merge" {
				s.mark(scriptRelation{}, staleRows)
				break
			}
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

func (s *waitState) createRelation(t scriptTokens) {
	t.take("or replace")
	t.take("local")
	t.take("global")
	t.take("temp")
	t.take("temporary")
	t.take("unlogged")
	if t.take("table") || t.take("materialized view") || t.take("view") {
		t.take("if not exists")
		s.mark(t.relation(), staleRelation)
	}
}

func (s *waitState) alterRelation(t scriptTokens) {
	t.take("if exists")
	t.take("only")
	t.take("(")
	rel := t.relation()
	t.take(")")
	t.take("*")
	switch {
	case rel.table == "":
		s.mark(scriptRelation{}, staleRelation)
	case t.take("rename to"):
		s.mark(rel, staleRelation)
		rel.table = t.name()
		s.mark(rel, staleRelation)
	case t.take("set schema"):
		s.mark(rel, staleRelation)
		rel.schema = t.name()
		s.mark(rel, staleRelation)
	default:
		s.mark(rel, staleColumns)
	}
}
