package migration

import (
	"math"
	"regexp"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v18"

	"github.com/pg-sage/sidecar/internal/sqlident"
)

// ruleAddColumnNotNull is ADD COLUMN ... NOT NULL (or PRIMARY KEY) with
// nothing to fill the column: PostgreSQL rejects it on any table that
// holds a row. An empty table takes it as a brief catalog change.
const ruleAddColumnNotNull = "ddl_add_column_not_null_no_default"

// addsUnfilledNotNull reports whether a column definition is NOT NULL and
// gives existing rows no value: no default but NULL, and not serial,
// identity or generated.
func addsUnfilledNotNull(def *pg_query.ColumnDef) bool {
	if isSerialType(def.GetTypeName()) {
		return false
	}
	notNull, filled := def.GetIsNotNull(), isValue(def.GetRawDefault())
	for _, n := range def.GetConstraints() {
		c := n.GetConstraint()
		switch c.GetContype() {
		case pg_query.ConstrType_CONSTR_NOTNULL, pg_query.ConstrType_CONSTR_PRIMARY:
			notNull = true
		case pg_query.ConstrType_CONSTR_DEFAULT:
			filled = filled || isValue(c.GetRawExpr())
		case pg_query.ConstrType_CONSTR_IDENTITY, pg_query.ConstrType_CONSTR_GENERATED:
			filled = true
		}
	}
	return notNull && !filled
}

// isValue reports whether a default expression is present and is not the
// NULL constant, cast or not.
func isValue(expr *pg_query.Node) bool {
	for expr.GetTypeCast() != nil {
		expr = expr.GetTypeCast().GetArg()
	}
	return expr != nil && !expr.GetAConst().GetIsnull()
}

var (
	reNotNullOption = regexp.MustCompile(`(?i)\b(?:NOT\s+NULL|PRIMARY\s+KEY)\b`)
	// reFilledColumn is a column that gives existing rows a value.
	reFilledColumn = regexp.MustCompile(
		`(?i)^(?:small|big)?serial[248]?\b|\b(?:DEFAULT|GENERATED)\b`)
	reNullDefault = regexp.MustCompile(`(?i)\bDEFAULT\s+NULL\b`)
	// reSetAction is a foreign key's ON DELETE / ON UPDATE action.
	reSetAction = regexp.MustCompile(`(?i)\bSET\s+(?:NULL|DEFAULT)\b`)
)

// unfilledNotNullColumn is addsUnfilledNotNull on a sanitized statement's
// text: the first such column of an ALTER TABLE, "" for none.
func unfilledNotNullColumn(stmt string) string {
	m := reAlterTableRest.FindStringSubmatch(stmt)
	if m == nil {
		return ""
	}
	for _, sub := range splitTopLevel(m[3]) {
		col := reAddColumnDef.FindStringSubmatch(sub)
		if col == nil || !isColumnIdent(col[1]) {
			continue
		}
		def := reSetAction.ReplaceAllString(topLevelWords(col[2]), "")
		def = reNullDefault.ReplaceAllString(def, "")
		if reNotNullOption.MatchString(def) && !reFilledColumn.MatchString(def) {
			return sqlident.Unquote(col[1])
		}
	}
	return ""
}

// topLevelWords drops quoted identifiers and everything in parentheses,
// so a keyword in a name, a CHECK or a call's arguments is not read as a
// column option.
func topLevelWords(s string) string {
	var b strings.Builder
	depth := 0
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '"':
			end, _ := skipIdentifier(s, i)
			i = end - 1
		case s[i] == '(':
			depth++
		case s[i] == ')':
			depth--
			b.WriteByte(' ')
		case depth == 0:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// raiseCertainFailure scores a migration that cannot succeed as risky
// whatever the table's size: ADD COLUMN ... NOT NULL without a default
// fails on one row as surely as on a million.
func raiseCertainFailure(risk *DDLRisk) {
	if risk.RuleID == ruleAddColumnNotNull && risk.StatsKnown && risk.EstimatedRows > 0 {
		risk.RiskScore = math.Max(risk.RiskScore, reviewRiskyScore)
	}
}

var (
	reRewriteAddNotNull = regexp.MustCompile(
		rewriteTable + `ADD\s+(?:COLUMN\s+)?(IF\s+NOT\s+EXISTS\s+)?(` +
			identRE + `)\s+(.+?)\s+NOT\s+NULL$`)
	// reColumnOption is a column option the rewrite does not carry over.
	reColumnOption = regexp.MustCompile(`(?i)\b(?:NULL|DEFAULT|CONSTRAINT|PRIMARY|UNIQUE|` +
		`REFERENCES|CHECK|GENERATED|COLLATE|STORAGE|COMPRESSION)\b`)
)

// nullableFirstRewrite adds the column nullable, which works on any table.
// Only the caller knows the value for existing rows, so the fill and the
// NOT NULL proof that needs it stay comments.
func nullableFirstRewrite(stmt string) string {
	m := reRewriteAddNotNull.FindStringSubmatch(stmt)
	if m == nil || m[2] != "" || !isColumnIdent(m[3]) || strings.ContainsAny(stmt, "\r\n") ||
		reColumnOption.MatchString(m[4]) || !reBuiltinType.MatchString(m[4]) {
		return ""
	}
	table, col := m[1], m[3]
	proof := notNullRewrite("ALTER TABLE " + table + " ALTER COLUMN " + col + " SET NOT NULL")
	return "ALTER TABLE " + table + " ADD COLUMN " + col + " " + m[4] + ";\n" +
		"-- Fill the existing rows in batches:\n" +
		"-- UPDATE " + table + " SET " + col + " = <value> WHERE " + col +
		" IS NULL AND <key range>;\n" +
		"-- Then prove no row is empty and set NOT NULL:\n" +
		"-- " + strings.ReplaceAll(proof, "\n", "\n-- ")
}
