package migration

import (
	"regexp"
	"strings"
)

// RegexClassifier implements SQLParser using regex/token matching over
// sanitized, statement-split SQL.
type RegexClassifier struct {
	rules []ruleDefinition
}

// NewRegexClassifier creates a classifier with the full rule catalog.
func NewRegexClassifier() *RegexClassifier {
	return &RegexClassifier{rules: ruleCatalog()}
}

// Classify matches a SQL text against all rules and returns every
// matching classification. The text is sanitized first (comments
// stripped, literals redacted) and split into statements, so batches
// such as "SET lock_timeout = '5s'; ALTER TABLE ..." are classified per
// statement. The server version is accepted for the SQLParser contract
// but no regex rule depends on it: every rule holds on the supported
// floor (PostgreSQL 14) and later.
func (rc *RegexClassifier) Classify(sql string, version int) []DDLClassification {
	return classifyText(sql, version, func(stmt string, _ int) ([]DDLClassification, bool) {
		return rc.classifyStatement(stmt), true
	}).All()
}

func (rc *RegexClassifier) classifyStatement(sql string) []DDLClassification {
	if c, ok := rc.changedObject(sql); ok {
		return []DDLClassification{c}
	}
	var results []DDLClassification
	results = append(results, rc.matchIndexRules(sql)...)
	if reAlterTable.MatchString(sql) {
		results = append(results, rc.matchConstraintRules(sql)...)
		results = append(results, rc.matchAlterColumnRules(sql)...)
		results = append(results, rc.matchAddColumnRules(sql)...)
		if len(results) == 0 {
			results = rc.metadataLock(sql)
		}
	}
	results = append(results, rc.matchDropRules(sql)...)
	results = append(results, rc.matchMaintenanceRules(sql)...)
	if reAlterTable.MatchString(sql) && hasTopLevelComma(sql) {
		// An ADD can take ACCESS EXCLUSIVE even when the only matched rule
		// is a foreign key. Do not inherit the weakest subcommand's lock.
		if len(results) == 0 {
			c := newClassification(rc.ruleByID("ddl_alter_table_lock"), sql)
			fillTableFromAlter(sql, &c)
			results = append(results, c)
		}
		for i := range results {
			results[i].LockLevel = lockAccessExclusive
		}
	}
	return results
}

var reDropNotNull = regexp.MustCompile(
	`(?i)\bALTER\s+(?:COLUMN\s+)?` + identRE + `\s+DROP\s+NOT\s+NULL$`)

// Record locking even when a scan or rewrite was avoided. Mark unfamiliar
// syntax unknown. Only the parser can apply a weaker lock to a mixed change.
func (rc *RegexClassifier) metadataLock(sql string) []DDLClassification {
	id := "ddl_alter_table_lock"
	shape := maskIdentifierWords(sql)
	switch {
	case reNotValid.MatchString(shape) && reAddFK.MatchString(shape):
		if !hasTopLevelComma(sql) {
			id = "ddl_alter_writer_lock"
		}
	case scriptWords(sql).containsClause("generated", "always", "as", "("),
		reDropNotNull.MatchString(shape), reKeyUsingIndex.MatchString(shape),
		reNotValid.MatchString(shape) && reAddCheckConstraint.MatchString(shape),
		reAddColumnDefault.MatchString(shape), provenAdditive(shape), addUnknownType(sql):
	default:
		return nil
	}
	c := newClassification(rc.ruleByID(id), sql)
	fillTableFromAlter(sql, &c)
	return []DDLClassification{c}
}

var displaySpace = regexp.MustCompile(`\s+`)

func collapseWhitespace(s string) string {
	return collapseOutsideNames(s, displaySpace)
}

// Use PostgreSQL's extra separator for matching while retaining vertical tabs
// in the displayed statement shared with UnprovenStatements.
func matchWhitespace(s string) string {
	if !strings.Contains(s, "\v") {
		return s
	}
	return collapseOutsideNames(s, pgWhitespace)
}

// Identifier whitespace is data. Never turn "tax  rates" into "tax rates" in
// the catalog lookup or in a guarded rewrite. Literals were already redacted.
func collapseOutsideNames(s string, space *regexp.Regexp) string {
	if !strings.Contains(s, `"`) {
		return space.ReplaceAllString(s, " ")
	}
	var out strings.Builder
	for {
		i := strings.IndexByte(s, '"')
		if i < 0 {
			out.WriteString(space.ReplaceAllString(s, " "))
			return out.String()
		}
		end, _ := skipIdentifier(s, i)
		out.WriteString(space.ReplaceAllString(s[:i], " "))
		out.WriteString(s[i:end])
		s = s[end:]
	}
}

// Hide words inside delimited names while retaining original byte offsets.
// Captured table and column names must come from the unmodified statement.
func maskIdentifierWords(sql string) string {
	if !strings.Contains(sql, `"`) {
		return sql
	}
	shape := []byte(sql)
	for i := 0; i < len(sql); i++ {
		if sql[i] != '"' {
			continue
		}
		end, closed := skipIdentifier(sql, i)
		for j := i + 1; j < end-1; j++ {
			shape[j] = '_'
		}
		if !closed {
			break
		}
		i = end - 1
	}
	return string(shape)
}

// Find the structural match before resolving quoted identifiers or expressions.
func structuralMatch(re *regexp.Regexp, sql string) []string {
	if !strings.Contains(sql, `"`) {
		return re.FindStringSubmatch(sql)
	}
	pairs := re.FindStringSubmatchIndex(maskIdentifierWords(sql))
	if pairs == nil {
		return nil
	}
	fields := make([]string, len(pairs)/2)
	for i := range fields {
		start, end := pairs[2*i], pairs[2*i+1]
		if start >= 0 {
			fields[i] = sql[start:end]
		}
	}
	return fields
}
