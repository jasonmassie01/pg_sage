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

// A recognized statement can still be impossible in an explicit transaction.
// This is a review condition, not a claim that a concurrent build locks writers.
func (t scriptTokens) mustRunOutsideTransaction() bool {
	switch {
	case t.take("vacuum"), t.take("create", "database"), t.take("drop", "database"):
		return true
	case t.take("create"):
		t.take("unique")
		return t.take("index", "concurrently")
	case t.take("drop"):
		return t.take("index", "concurrently")
	case t.take("reindex"):
		return t.containsClause("concurrently") || t.take("database") ||
			t.take("schema") || t.take("system")
	case t.take("alter", "table"):
		return t.containsClause("detach", "partition") && t.containsClause("concurrently")
	}
	return false
}

func (s waitState) transactionNote(t scriptTokens, found []DDLClassification, inTx bool) string {
	if s.readOnly && len(t) > 0 {
		switch t[0] {
		case "create", "alter", "drop", "comment", "grant", "revoke", "truncate":
			return "This change needs a read-write transaction. The script selected read-only mode."
		}
	}
	if !inTx {
		return ""
	}
	if t.mustRunOutsideTransaction() {
		return "Run this command outside the transaction block."
	}
	for _, c := range found {
		// The grammar knows the target and whether an option was enabled.
		if c.topLevelOnly {
			return "Run this command outside the transaction block."
		}
		switch c.RuleID {
		case "ddl_constraint_not_valid", "ddl_fk_not_valid", "ddl_set_not_null",
			ruleAddColumnNotNull:
			return "Commit the change that adds the constraint before validating it. " +
				"The first lock is held until commit."
		case "ddl_index_not_concurrent", "ddl_drop_index_not_concurrent",
			"ddl_reindex_not_concurrent", "ddl_detach_partition_not_concurrent":
			return "A concurrent alternative needs a separate step outside this transaction."
		}
	}
	return ""
}

// Identify an actual conditional clause, including when there is no whitespace
// between a quoted identifier and a keyword. Never treat a quoted IF as syntax.
func (t scriptTokens) conditionalAdd() bool {
	if !t.take("alter", "table") {
		return false
	}
	t.take("if", "exists")
	t.take("only")
	t.take("(")
	t.relation()
	t.take(")")
	t.take("*")
	for len(t) > 0 {
		if t.take("add") {
			t.take("column")
			if t.take("if", "not", "exists") {
				return true
			}
		}
		if len(t) > 0 {
			t = t[1:]
		}
	}
	return false
}

func (s waitState) applyContext(stmt string, words scriptTokens, found []DDLClassification) {
	if len(found) == 0 {
		return
	}
	conditional := words.conditionalAdd()
	note := ""
	switch {
	case strings.ContainsAny(stmt, "\r\n"):
		note = "A name spans lines. Keep it out of backfill comments and review the SQL by hand."
	case conditional:
		note = "Check whether the column already exists before changing it or filling rows."
	case s.pathChanged && !independentNames(stmt):
		note = "The schema context changed. Qualify every dependent name before copying this SQL."
	case s.changedDependency(words):
		note = "An earlier step changed a referenced object. Recheck it before copying this SQL."
	case s.active:
		note = "Keep the earlier lock timeout in the same session."
	}
	for i := range found {
		c := &found[i]
		c.conditional = conditional
		c.adviceNote = note
		if c.TableName == "" {
			continue
		}
		c.unknownPath = c.SchemaName == "" && (s.pathChanged || s.tempShadow(c.TableName))
		target := scriptRelation{c.SchemaName, c.TableName}
		c.stale = s.changed(target, c.ColumnName)
		// An empty column covers all referenced columns (e.g. an index).
		// A known single-column type still has usable, scoped evidence.
		if c.stale&staleColumns != 0 {
			c.adviceNote = "An earlier step changed this table. Verify column names and " +
				"definitions before copying this change."
		}
		if c.stale&staleRows != 0 {
			c.adviceNote = "An earlier change can alter this table or its rows. " +
				"Recheck the size and target after that step."
		}
	}
}

// The primary risk target is not always every relation a rewrite uses.
// Collect the remaining names independently of whether a table read is due.
func (t scriptTokens) dependencies() []scriptRelation {
	var names []scriptRelation
	switch {
	case t.take("drop", "index"), t.take("drop", "table"):
		t.take("concurrently")
		t.take("if", "exists")
		for {
			names = append(names, t.relation())
			if !t.take(",") {
				break
			}
		}
	case t.take("reindex"):
		if t.take("(") {
			for len(t) > 0 && !t.take(")") {
				t = t[1:]
			}
		}
		if t.take("index") || t.take("table") {
			t.take("concurrently")
			names = append(names, t.relation())
		}
	case t.take("alter", "table"):
		for i := range t {
			rest := t[i:]
			if rest.take("references") || rest.take("detach", "partition") ||
				rest.take("attach", "partition") || rest.take("using", "index") {
				names = append(names, rest.relation())
			}
		}
	}
	return names
}

func (s waitState) changedDependency(t scriptTokens) bool {
	if len(s.changes) == 0 {
		return false
	}
	mask := staleColumns
	if t.containsClause("index") {
		mask |= staleIndexes
	}
	for _, rel := range t.dependencies() {
		if rel.table == "" || s.changed(rel, "")&mask != 0 {
			return true
		}
	}
	return false
}

func (s waitState) tempShadow(table string) bool {
	for _, change := range s.changes {
		if change.schema == "pg_temp" && (change.table == table || change.table == "") {
			return true
		}
	}
	return false
}
