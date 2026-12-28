package migration

import (
	"regexp"
	"strings"
)

// Once a script changes its namespace, only copy SQL whose complete shape
// proves its dependencies. In particular a qualified child says nothing about
// its parent, or the functions, operators and types used inside an expression.
const (
	explicitName = identRE + `\s*\.\s*` + identRE
	columnList   = `\(\s*` + identRE + `(?:\s*,\s*` + identRE + `)*\s*\)`
)

var (
	independentIndex = regexp.MustCompile(`(?i)^(?:DROP INDEX (?:IF EXISTS )?|` +
		`REINDEX (?:TABLE|INDEX) |REFRESH MATERIALIZED VIEW )` + explicitName + `$`)
	independentBuild = regexp.MustCompile(`(?i)^CREATE (?:UNIQUE )?INDEX ` +
		`(?:IF NOT EXISTS )?(?:` + identRE + ` )?ON (?:ONLY )?` + explicitName +
		`\s*` + columnList + `$`)
	independentAlter = regexp.MustCompile(`(?i)^(?:DETACH PARTITION ` + explicitName +
		`|ADD (?:CONSTRAINT ` + identRE + ` )?FOREIGN KEY\s*` + columnList +
		`\s*REFERENCES ` + explicitName + `(?:\s*` + columnList + `)?(?: NOT VALID)?` +
		`|(?:DROP (?:COLUMN |CONSTRAINT )?|VALIDATE CONSTRAINT )` + identRE +
		`|ALTER (?:COLUMN )?` + identRE + ` (?:SET|DROP) NOT NULL` +
		`|ADD (?:COLUMN )?` + identRE + ` (?:INT|INTEGER|SMALLINT|BIGINT|BOOLEAN|` +
		`DOUBLE PRECISION|REAL|pg_catalog\.` + identRE + `)(?: NOT NULL)?)$`)
)

func independentNames(stmt string) bool {
	if independentIndex.MatchString(stmt) || independentBuild.MatchString(stmt) {
		return true
	}
	m := reAlterTableRest.FindStringSubmatch(stmt)
	return m != nil && m[1] != "" && independentAlter.MatchString(m[3])
}

// Identify an actual conditional clause, including when there is no whitespace
// between a quoted identifier and a keyword. Never treat a quoted IF as syntax.
func conditionalAdd(stmt string) bool {
	t := scriptWords(stmt)
	if !t.take("alter table") {
		return false
	}
	t.take("if exists")
	t.take("only")
	t.take("(")
	t.relation()
	t.take(")")
	t.take("*")
	for len(t) > 0 {
		if t.take("add") {
			t.take("column")
			if t.take("if not exists") {
				return true
			}
		}
		if len(t) > 0 {
			t = t[1:]
		}
	}
	return false
}

func (s waitState) applyContext(stmt string, found []DDLClassification) {
	if len(found) == 0 {
		return
	}
	conditional := conditionalAdd(stmt)
	note := ""
	switch {
	case strings.ContainsAny(stmt, "\r\n"):
		note = "A name spans lines. Keep it out of backfill comments and review the SQL by hand."
	case conditional:
		note = "Check whether the column already exists before changing it or filling rows."
	case s.pathChanged && !independentNames(stmt):
		note = "The schema context changed. Qualify every dependent name before copying this SQL."
	}
	for i := range found {
		c := &found[i]
		c.conditional = conditional
		c.adviceNote = note
		if c.TableName == "" {
			continue
		}
		c.unknownPath = s.pathChanged && c.SchemaName == ""
		c.stale = s.changed(c.SchemaName, c.TableName)
		if c.stale&staleRows != 0 {
			c.adviceNote = "An earlier change can alter this table or its rows. " +
				"Recheck the size and target after that step."
		}
	}
}
