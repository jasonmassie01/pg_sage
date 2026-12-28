package migration

import (
	"slices"

	pg "github.com/pganalyze/pg_query_go/v18"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// A newer parser is no evidence that the target understands the same syntax.
// Inspect nested column definitions too, including implicit virtual columns.
func (m astMapper) grammarAllowed(root *pg.Node) bool {
	if m.major >= 18 {
		return true
	}
	return walkMessages(root.ProtoReflect(), func(msg protoreflect.Message) bool {
		switch c := msg.Interface().(type) {
		case *pg.IndexStmt:
			return m.major >= 15 || !c.GetNullsNotDistinct()
		case *pg.ATAlterConstraint:
			return !c.GetAlterEnforceability() && !c.GetAlterInheritability()
		case *pg.Constraint:
			if m.major < 15 && c.GetNullsNotDistinct() {
				return false
			}
			switch c.GetContype() {
			case pg.ConstrType_CONSTR_GENERATED:
				return c.GetGeneratedKind() != "v"
			case pg.ConstrType_CONSTR_NOTNULL:
				return len(c.GetKeys()) == 0 && !c.GetIsNoInherit()
			case pg.ConstrType_CONSTR_ATTR_NOT_ENFORCED, pg.ConstrType_CONSTR_ATTR_ENFORCED:
				return false
			case pg.ConstrType_CONSTR_CHECK, pg.ConstrType_CONSTR_FOREIGN:
				return !m.hasEnforcementClause() && !c.GetFkWithPeriod() && !c.GetPkWithPeriod()
			}
			return !c.GetWithoutOverlaps()
		}
		return true
	})
}

func (m astMapper) hasEnforcementClause() bool {
	return slices.Contains(scriptWords(m.stmt), "enforced")
}

func disabledConstraint(c *pg.Constraint) bool {
	switch c.GetContype() {
	case pg.ConstrType_CONSTR_ATTR_NOT_ENFORCED:
		return true
	case pg.ConstrType_CONSTR_CHECK, pg.ConstrType_CONSTR_FOREIGN:
		return !c.GetIsEnforced()
	}
	return false
}

func disablesColumnCheck(n *pg.Node) bool {
	return n.GetConstraint().GetContype() == pg.ConstrType_CONSTR_ATTR_NOT_ENFORCED
}

func (m astMapper) createTable(s *pg.CreateStmt) ([]DDLClassification, bool) {
	known := createTableKnown(s)
	if !m.hasEnforcementClause() {
		return nil, known
	}
	enabled := walkMessages(s.ProtoReflect(), func(msg protoreflect.Message) bool {
		c, ok := msg.Interface().(*pg.Constraint)
		return !ok || !disabledConstraint(c)
	})
	if enabled {
		return nil, known
	}
	c := m.rule("ddl_constraint_disabled", s.GetRelation())
	return []DDLClassification{c}, known && m.major >= 18
}

func (m astMapper) alterConstraint(c *pg.ATAlterConstraint) ([]DDLClassification, string, bool) {
	if !c.GetAlterEnforceability() {
		return nil, lockAccessExclusive, true
	}
	id := "ddl_constraint_disabled"
	if c.GetIsEnforced() {
		id = "ddl_constraint_enforce"
	}
	rule := m.rule(id, nil)
	if m.major == 18 {
		rule.SafeAlternative += " Only foreign keys support this on PostgreSQL 18."
	}
	// A name alone cannot distinguish a CHECK from a foreign key.
	return []DDLClassification{rule}, lockAccessExclusive, m.major >= 19
}
