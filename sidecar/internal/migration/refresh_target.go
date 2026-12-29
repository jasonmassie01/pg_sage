package migration

import "context"

type refreshRelation struct {
	scriptRelation
	database string
	changes  *catalogDelta
}

// Let the grammar decode Unicode escapes, including those in schema names.
// A portable build cannot reliably decode them from redacted SQL.
func (t scriptTokens) refreshName(stmt string) refreshRelation {
	if t.containsClause("u", "&") {
		tree, err := parseStatement(stmt)
		if err != nil || len(tree.GetStmts()) != 1 {
			return refreshRelation{}
		}
		r := tree.GetStmts()[0].GetStmt().GetRefreshMatViewStmt().GetRelation()
		return refreshRelation{
			scriptRelation: scriptRelation{r.GetSchemaname(), r.GetRelname()},
			database:       r.GetCatalogname(),
		}
	}
	var rel refreshRelation
	rel.table = t.name()
	if t.take(".") {
		rel.schema, rel.table = rel.table, t.name()
	}
	if t.take(".") {
		rel.database, rel.schema, rel.table = rel.schema, rel.table, t.name()
	}
	t.take("with", "data")
	if len(t) != 0 {
		return refreshRelation{}
	}
	return rel
}

// A qualified, populated view may pass the gate. Its refresh still holds an
// EXCLUSIVE lock, which can delay a second scheduled refresh until commit.
func refreshAnnotations(rel *refreshRelation) []Annotation {
	if rel == nil {
		return nil
	}
	table := qualifiedTable(rel.schema, rel.table)
	return []Annotation{{
		RuleID: "ddl_refresh_concurrent", Table: qualifiedTable(rel.database, table),
		LockLevel:       "EXCLUSIVE",
		Description:     "EXCLUSIVE permits ordinary reads, but another refresh must wait.",
		SafeAlternative: "Schedule one refresh at a time and bound the lock wait.",
	}}
}

// A blocking refresh WITH NO DATA deliberately leaves the view unscannable.
// Recommending CONCURRENTLY here would produce a statement PostgreSQL rejects.
func (s waitState) refreshTarget(stmt string, t scriptTokens) (*refreshRelation, string) {
	if !t.take("refresh", "materialized", "view") {
		return nil, ""
	}
	if t.containsClause("with", "no", "data") {
		return nil, "WITH NO DATA empties the view and cannot be combined with CONCURRENTLY."
	}
	if !t.take("concurrently") {
		return nil, ""
	}
	rel := t.refreshName(stmt)
	if rel.table == "" {
		return &rel, "The refresh target is unclear. Verify the schema and view name."
	}
	if s.changed(rel.scriptRelation, "") != 0 {
		return &rel, "Recheck the view and its unique index after the preceding change."
	}
	rel.changes = s.lastChange()
	return &rel, ""
}

// Trace losses back to the original catalog names only for this probe. A
// qualified rename frees the old name, so a later drop of that name cannot
// affect the renamed key. An unqualified rename may refer to another schema.
func (rel refreshRelation) lostKeys() []string {
	lost := make(map[string]bool)
	for d := rel.changes; d != nil; d = d.previous {
		if d.keepsKey || d.stale&(staleColumns|staleIndexes) == 0 ||
			!d.matches(scriptRelation{schema: rel.schema}) {
			continue
		}
		if d.renamedTo == "" || lost[d.renamedTo] {
			lost[d.table] = true
		} else if d.schema != "" {
			delete(lost, d.table)
		}
	}
	names := make([]string, 0, len(lost))
	for name := range lost {
		names = append(names, name)
	}
	return names
}

// PostgreSQL needs an immediate unique B-tree index of ordinary columns
// covering all rows. A matching index alone cannot populate an empty view.
const canRefreshSQL = `
SELECT $3::text = '' OR $3 = pg_catalog.current_database()::text, EXISTS (
    SELECT 1 FROM pg_catalog.pg_class v
    JOIN pg_catalog.pg_namespace n ON n.oid = v.relnamespace
    JOIN pg_catalog.pg_index i ON i.indrelid = v.oid
    JOIN pg_catalog.pg_class idx ON idx.oid = i.indexrelid
    JOIN pg_catalog.pg_am am ON am.oid = idx.relam
    WHERE n.nspname = $1 AND v.relname = $2 AND v.relkind = 'm'
      AND v.relispopulated AND am.amname = 'btree'
      AND idx.relname::text <> ALL (coalesce($4::text[], '{}'::text[]))
      AND i.indisunique AND i.indisvalid AND i.indisready AND i.indimmediate
      AND i.indpred IS NULL AND i.indexprs IS NULL
      AND i.indnatts > 0 AND 0 < ALL (i.indkey))`

func (ra *RiskAssessor) checkTarget(ctx context.Context, st ClassifiedStatement) (string, error) {
	if st.indexTarget != nil {
		return ra.checkIndex(ctx, st.indexTarget, &DDLRisk{})
	}
	rel := st.refreshTarget
	if rel == nil {
		return "", nil
	}
	if rel.schema == "" {
		return "Qualify the materialized view with its schema before checking the refresh.", nil
	}
	var current, ok bool
	err := ra.catalog().QueryRow(ctx, canRefreshSQL, rel.schema, rel.table,
		rel.database, rel.lostKeys()).Scan(&current, &ok)
	if err != nil {
		return "The view could not be checked. Retry the catalog read.", err
	}
	if !current {
		return "The refresh names a different database. Verify the target connection.", nil
	}
	if !ok {
		return "Verify the view is populated and has a valid unique index on ordinary " +
			"columns covering every row.", nil
	}
	return "", nil
}
