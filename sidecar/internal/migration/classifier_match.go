package migration

import (
	"regexp"
	"strings"

	"github.com/pg-sage/sidecar/internal/sqlident"
)

// Preserve the lock floor even if a portable build cannot check the body.
func (rc *RegexClassifier) changedObject(sql string) (DDLClassification, bool) {
	t := scriptWords(sql)
	var id string
	switch {
	case t.take("alter", "sequence"):
		t.take("if", "exists")
		id = "ddl_alter_sequence"
	case t.take("create", "or", "replace"):
		if !t.take("temporary") {
			t.take("temp")
		}
		t.take("recursive")
		if t.take("view") {
			id = "ddl_replace_view"
		}
	}
	if id == "" {
		return DDLClassification{}, false
	}
	c := newClassification(rc.ruleByID(id), sql)
	rel := t.relation()
	c.SchemaName, c.TableName = rel.schema, rel.table
	return c, true
}

// matchIndexRules checks CREATE INDEX without CONCURRENTLY.
func (rc *RegexClassifier) matchIndexRules(sql string) []DDLClassification {
	b := scriptWords(sql).indexBuild()
	if b == nil || b.concurrent {
		return nil
	}
	c := newClassification(rc.ruleByID("ddl_index_not_concurrent"), sql)
	c.SchemaName, c.TableName = b.schema, b.table
	if b.complete {
		c.SafeAlternative = concurrentIndexSQL(sql, c.SafeAlternative)
	} else {
		c.SafeAlternative = ""
	}
	return []DDLClassification{c}
}

// concurrentIndexSQL rewrites the observed CREATE INDEX into its
// CONCURRENTLY form (G7-B34). If the statement contained a literal
// (redacted to '***', e.g. in a partial-index predicate) the rewrite
// would not be the same index, so the prose fallback is returned.
func concurrentIndexSQL(sql, fallback string) string {
	if strings.Contains(sql, redactedLiteral) || !reCreateIndexPrefix.MatchString(sql) {
		return fallback
	}
	return reCreateIndexPrefix.ReplaceAllString(
		trimSQL(sql), "CREATE ${1}INDEX CONCURRENTLY ")
}

// matchConstraintRules checks ADD CHECK, ADD FK without NOT VALID and
// ADD PRIMARY KEY / UNIQUE that builds an index inline.
func (rc *RegexClassifier) matchConstraintRules(sql string) []DDLClassification {
	var results []DDLClassification
	shape := maskIdentifierWords(sql)
	hasNotValid := reNotValid.MatchString(shape)
	words := scriptWords(shape)
	disabled := words.containsClause("not", "enforced")
	add := func(id string) {
		c := newClassification(rc.ruleByID(id), sql)
		fillTableFromAlter(sql, &c)
		results = append(results, c)
	}
	if disabled {
		add("ddl_constraint_disabled")
	}
	if reAddCheckConstraint.MatchString(shape) && !hasNotValid && !disabled {
		add("ddl_constraint_not_valid")
	}
	if reAddFK.MatchString(shape) && !hasNotValid && !disabled {
		add("ddl_fk_not_valid")
	}
	if reAddKey.MatchString(shape) && words.containsClause("primary", "key", "using", "index") {
		add("ddl_primary_key_null_scan")
	}
	if reAddKey.MatchString(shape) && !reKeyUsingIndex.MatchString(shape) {
		if words.containsClause("without", "overlaps") {
			add("ddl_temporal_key")
		} else {
			add("ddl_add_key_builds_index")
		}
	}
	return results
}

// matchAlterColumnRules checks SET EXPRESSION, SET NOT NULL and ALTER TYPE.
func (rc *RegexClassifier) matchAlterColumnRules(sql string) []DDLClassification {
	var results []DDLClassification
	if m := structuralMatch(reSetExpression, sql); m != nil && isColumnIdent(m[1]) {
		c := newClassification(rc.ruleByID("ddl_set_expression"), sql)
		fillTableFromAlter(sql, &c)
		c.ColumnName = sqlident.Unquote(m[1])
		results = append(results, c)
	}
	if m := structuralMatch(reSetNotNull, sql); m != nil && isColumnIdent(m[1]) {
		c := newClassification(rc.ruleByID("ddl_set_not_null"), sql)
		fillTableFromAlter(sql, &c)
		c.ColumnName = sqlident.Unquote(m[1])
		results = append(results, c)
	}
	if m := structuralMatch(reAlterType, sql); m != nil && isColumnIdent(m[1]) {
		c := newClassification(rc.ruleByID("ddl_alter_type_rewrite"), sql)
		fillTableFromAlter(sql, &c)
		c.ColumnName = sqlident.Unquote(m[1])
		// A USING expression can compute any value, a COLLATE clause
		// rebuilds the column's indexes, and a second type change is not
		// the one this match names: each stays a rewrite, with no
		// TargetType for refineAlterType to clear it with.
		if !reUsingOrCollate.MatchString(maskIdentifierWords(m[0])) &&
			len(reAlterType.FindAllStringIndex(maskIdentifierWords(sql), 2)) == 1 {
			c.TargetType = trimSQL(m[2])
		}
		results = append(results, c)
	}
	return results
}

// matchAddColumnRules checks ADD COLUMN with a volatile default or a
// generated/serial/identity column. A constant DEFAULT is a catalog-only
// change on PostgreSQL 11+, so it is not flagged. NOT NULL with nothing
// to fill the column is: it fails on a table with rows.
func (rc *RegexClassifier) matchAddColumnRules(sql string) []DDLClassification {
	var results []DDLClassification
	if addColumnRewrites(sql) {
		c := newClassification(rc.ruleByID("ddl_add_column_volatile_default"), sql)
		fillTableFromAlter(sql, &c)
		results = append(results, c)
	}
	if col := unfilledNotNullColumn(sql); col != "" {
		c := newClassification(rc.ruleByID(ruleAddColumnNotNull), sql)
		fillTableFromAlter(sql, &c)
		c.ColumnName = col
		results = append(results, c)
	}
	return results
}

// addColumnRewrites reports whether any ADD COLUMN clause rewrites the
// table. Each ADD is read on its own, so an ADD CONSTRAINT or a constant
// default in another clause cannot hide a volatile one (the parse-tree
// mapping checks every subcommand too; env-cgo-b).
func addColumnRewrites(sql string) bool {
	table := reAlterTableRest.FindStringSubmatch(sql)
	if table == nil {
		return false
	}
	for _, sub := range splitTopLevel(table[3]) {
		if m := structuralMatch(reAddColumnDefault, sub); m != nil &&
			isColumnIdent(m[1]) && isVolatileDefault(m[2]) {
			return true
		}
		if m := structuralMatch(reAddColumnGenerated, sub); m != nil && isColumnIdent(m[1]) {
			return true
		}
	}
	return false
}

// matchDropRules checks DROP COLUMN (COLUMN keyword optional inside
// ALTER TABLE) and DROP TABLE.
func (rc *RegexClassifier) matchDropRules(sql string) []DDLClassification {
	var results []DDLClassification
	if reAlterTable.MatchString(sql) && hasDroppedColumn(maskIdentifierWords(sql)) {
		c := newClassification(rc.ruleByID("ddl_drop_column"), sql)
		fillTableFromAlter(sql, &c)
		results = append(results, c)
	}
	if reDropTable.MatchString(sql) {
		c := newClassification(rc.ruleByID("ddl_drop_table"), sql)
		fillTarget(reDropTable, sql, &c)
		results = append(results, c)
	}
	return results
}

func hasDroppedColumn(sql string) bool {
	for _, m := range reDropColumn.FindAllStringSubmatch(sql, -1) {
		if m[1] != "" || isColumnIdent(m[2]) {
			return true
		}
	}
	return false
}

// matchMaintenanceRules checks REINDEX, VACUUM FULL, REFRESH, CLUSTER,
// SET TABLESPACE, and ATTACH PARTITION.
func (rc *RegexClassifier) matchMaintenanceRules(sql string) []DDLClassification {
	var results []DDLClassification

	results = append(results, rc.matchReindex(sql)...)
	results = append(results, rc.matchVacuumFull(sql)...)
	results = append(results, rc.matchRefresh(sql)...)
	results = append(results, rc.matchCluster(sql)...)
	results = append(results, rc.matchSetTablespace(sql)...)
	results = append(results, rc.matchAttachPartition(sql)...)

	return results
}

func (rc *RegexClassifier) matchReindex(sql string) []DDLClassification {
	if !reReindex.MatchString(sql) || reReindexConcurrently.MatchString(maskIdentifierWords(sql)) {
		return nil
	}
	c := newClassification(rc.ruleByID("ddl_reindex_not_concurrent"), sql)
	fillTarget(reReindexTarget, sql, &c)
	return []DDLClassification{c}
}

func (rc *RegexClassifier) matchVacuumFull(sql string) []DDLClassification {
	if !reVacuumFull.MatchString(maskIdentifierWords(sql)) {
		return nil
	}
	c := newClassification(rc.ruleByID("ddl_vacuum_full"), sql)
	fillTarget(reVacuumTarget, sql, &c)
	return []DDLClassification{c}
}

func (rc *RegexClassifier) matchRefresh(sql string) []DDLClassification {
	if !reRefreshMatView.MatchString(sql) {
		return nil
	}
	if reRefreshConcurrently.MatchString(sql) {
		return nil
	}
	c := newClassification(rc.ruleByID("ddl_refresh_not_concurrent"), sql)
	fillTarget(reRefreshTarget, sql, &c)
	return []DDLClassification{c}
}

func (rc *RegexClassifier) matchCluster(sql string) []DDLClassification {
	if !reCluster.MatchString(sql) {
		return nil
	}
	c := newClassification(rc.ruleByID("ddl_cluster"), sql)
	fillTarget(reClusterTarget, sql, &c)
	return []DDLClassification{c}
}

func (rc *RegexClassifier) matchSetTablespace(sql string) []DDLClassification {
	if !reSetTablespace.MatchString(maskIdentifierWords(sql)) {
		return nil
	}
	r := rc.ruleByID("ddl_set_tablespace")
	c := newClassification(r, sql)
	fillTableFromAlter(sql, &c)
	return []DDLClassification{c}
}

func (rc *RegexClassifier) matchAttachPartition(
	sql string,
) []DDLClassification {
	if !reAttachPartition.MatchString(maskIdentifierWords(sql)) {
		return nil
	}
	r := rc.ruleByID("ddl_attach_partition_no_check")
	c := newClassification(r, sql)
	fillTableFromAlter(sql, &c)
	return []DDLClassification{c}
}

// Grammar-dependent options must not inherit a positive decision just because
// the beginning of a statement also matches a simpler, older form.
func needsParsedOptions(stmt string) bool {
	words := scriptWords(stmt)
	if words.take("reindex", "(") {
		return true
	}
	if !words.take("create") && !words.take("alter") {
		return false
	}
	return words.containsClause("generated", "always", "as", "(") ||
		words.containsClause("set", "expression", "as", "(") ||
		words.containsClause("enforced") || words.containsClause("without", "overlaps") ||
		words.containsClause("nulls", "not", "distinct")
}

func hasReindexOptions(stmt string) bool {
	words := scriptWords(stmt)
	return words.take("reindex", "(")
}

func (t scriptTokens) containsClause(clause ...string) bool {
	for i := range t {
		rest := t[i:]
		if rest.take(clause...) {
			return true
		}
	}
	return false
}

// Even a non-built-in type needs an exclusive lock. Its definition might
// add work that the portable reader cannot prove, so do not offer a rewrite.
var namedType = regexp.MustCompile("^" + qualifiedRE + "$")

func addUnknownType(sql string) bool {
	table := reAlterTableRest.FindStringSubmatch(sql)
	if table == nil {
		return false
	}
	add := reAddColumnDef.FindStringSubmatch(table[3])
	return add != nil && isColumnIdent(add[1]) && namedType.MatchString(add[2]) &&
		!reBuiltinType.MatchString(add[2])
}
