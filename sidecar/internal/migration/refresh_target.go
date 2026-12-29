package migration

import "context"

// A qualified, populated view may pass the gate. Its refresh still holds an
// EXCLUSIVE lock, which can delay a second scheduled refresh until commit.
func refreshAnnotations(rel *scriptRelation) []Annotation {
	if rel == nil || rel.table == "" {
		return nil
	}
	return []Annotation{{
		RuleID: "ddl_refresh_concurrent", Table: qualifiedTable(rel.schema, rel.table),
		LockLevel:       "EXCLUSIVE",
		Description:     "EXCLUSIVE permits ordinary reads, but another refresh must wait.",
		SafeAlternative: "Schedule one refresh at a time and bound the lock wait.",
	}}
}

// A blocking refresh WITH NO DATA deliberately leaves the view unscannable.
// Recommending CONCURRENTLY here would produce a statement PostgreSQL rejects.
func (s waitState) refreshTarget(t scriptTokens) (*scriptRelation, string) {
	if !t.take("refresh", "materialized", "view") {
		return nil, ""
	}
	if t.containsClause("with", "no", "data") {
		return nil, "WITH NO DATA empties the view and cannot be combined with CONCURRENTLY."
	}
	if !t.take("concurrently") {
		return nil, ""
	}
	rel := t.relation()
	if s.changed(rel, "") != 0 {
		return &rel, "Recheck the view and its unique index after the preceding change."
	}
	return &rel, ""
}

// PostgreSQL needs an immediate unique B-tree index of ordinary columns
// covering all rows. A matching index alone cannot populate an empty view.
const canRefreshSQL = `
SELECT EXISTS (
    SELECT 1 FROM pg_catalog.pg_class v
    JOIN pg_catalog.pg_namespace n ON n.oid = v.relnamespace
    JOIN pg_catalog.pg_index i ON i.indrelid = v.oid
    JOIN pg_catalog.pg_class idx ON idx.oid = i.indexrelid
    JOIN pg_catalog.pg_am am ON am.oid = idx.relam
    WHERE n.nspname = $1 AND v.relname = $2 AND v.relkind = 'm'
      AND v.relispopulated AND am.amname = 'btree'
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
	var ok bool
	err := ra.catalog().QueryRow(ctx, canRefreshSQL, rel.schema, rel.table).Scan(&ok)
	if err != nil {
		return "The view could not be checked. Retry the catalog read.", err
	}
	if !ok {
		return "Verify the view is populated and has a valid unique index on ordinary " +
			"columns covering every row.", nil
	}
	return "", nil
}
