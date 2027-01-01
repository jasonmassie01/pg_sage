package migration

import (
	"regexp"

	"github.com/pg-sage/sidecar/internal/sqlident"
)

// ruleByID returns the rule definition for a given rule ID.
// Panics if the rule does not exist (programming error).
func (rc *RegexClassifier) ruleByID(id string) ruleDefinition {
	for _, r := range rc.rules {
		if r.ID == id {
			return r
		}
	}
	panic("migration: unknown rule ID: " + id)
}

// newClassification builds a DDLClassification from a rule and SQL.
func newClassification(r ruleDefinition, sql string) DDLClassification {
	return DDLClassification{
		RuleID:          r.ID,
		Statement:       sql,
		LockLevel:       r.LockLevel,
		RequiresRewrite: r.RequiresRewrite,
		SafeAlternative: r.SafeAltTemplate,
		Description:     r.Description,
	}
}

// fillTarget copies the (schema, name) groups of re's first match into
// c. Bare keywords (e.g. VACUUM FULL with no table) are ignored.
func fillTarget(re *regexp.Regexp, sql string, c *DDLClassification) {
	m := structuralMatch(re, sql)
	if len(m) < 3 || !isColumnIdent(m[len(m)-1]) {
		return
	}
	if schema := m[len(m)-2]; schema != "" {
		c.SchemaName = sqlident.Unquote(schema)
	}
	c.TableName = sqlident.Unquote(m[len(m)-1])
}

// fillTableFromOnClause extracts schema.table from an "ON table" clause
// (e.g., CREATE INDEX ... ON myschema.mytable).
func fillTableFromOnClause(sql string, c *DDLClassification) {
	fillTarget(reIndexOnTable, sql, c)
}

// fillTableFromAlter extracts schema.table from ALTER TABLE statements.
func fillTableFromAlter(sql string, c *DDLClassification) {
	fillTarget(reAlterTable, sql, c)
}

// Reuse the same commands for log input and the server activity query.
// Word boundaries use \b in Go and \y in PostgreSQL.
const watchedDDL = `(ALTER|CREATE\s+(UNIQUE\s+)?INDEX|DROP|REINDEX|VACUUM|REFRESH|CLUSTER|` +
	`CREATE\s+OR\s+REPLACE\s+((TEMP|TEMPORARY)\s+)?(RECURSIVE\s+)?VIEW|REPACK)`

var ddlLead = regexp.MustCompile(`(?i)^` + watchedDDL + `\b`)

// isDDLKeyword returns true if any statement in the (possibly
// multi-statement, commented) SQL starts with a DDL keyword that the
// migration advisor cares about.
func isDDLKeyword(sql string) bool {
	for _, stmt := range splitStatements(sanitizeDDL(sql)) {
		if ddlLead.MatchString(stmt) {
			return true
		}
	}
	return false
}
