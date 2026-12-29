package migration

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// The portable reader and the connected index probe need a complete definition.
// Keep the observed lock even when a clause or expression needs manual review.
type indexBuild struct {
	scriptRelation
	name                             string
	keys                             []string
	nkeys                            int // keys[:nkeys] excludes INCLUDE payload
	concurrent, complete, expression bool
}

func (t scriptTokens) indexBuild() *indexBuild {
	if !t.take("create") {
		return nil
	}
	unique := t.take("unique")
	if !t.take("index") {
		return nil
	}
	b := &indexBuild{concurrent: t.take("concurrently")}
	if t.take("if", "not", "exists") || len(t) > 0 && t[0] != "on" {
		if b.name = t.indexIdent(); b.name == "" {
			return b
		}
	}
	if !t.take("on") {
		return b
	}
	t.take("only")
	b.table = t.indexIdent()
	if t.take(".") && b.table != "" {
		b.schema, b.table = b.table, t.indexIdent()
	}
	t.take("using", "btree")
	if b.table == "" || !b.columns(&t, false) {
		return b
	}
	b.nkeys = len(b.keys)
	if t.take("include") && !b.columns(&t, true) {
		return b
	}
	if unique && t.take("nulls") {
		t.take("not")
		if !t.take("distinct") {
			return b
		}
	}
	b.complete = len(t) == 0 && len(b.keys) <= 32
	return b
}

func (t *scriptTokens) indexIdent() string {
	if len(*t) == 0 {
		return ""
	}
	w := (*t)[0]
	if w[0] == '$' || w[0] >= '0' && w[0] <= '9' || w == "on" || w == "concurrently" {
		return ""
	}
	return t.name()
}

func (b *indexBuild) columns(t *scriptTokens, include bool) bool {
	if !t.take("(") {
		return false
	}
	for {
		lower := !include && t.take("lower", "(")
		key := t.indexIdent()
		if key == "" || lower && !t.take(")") {
			return false
		}
		b.expression = b.expression || lower
		b.keys = append(b.keys, key)
		if !include {
			if !t.take("asc") {
				t.take("desc")
			}
			if t.take("nulls") && !t.take("first") && !t.take("last") {
				return false
			}
		}
		if !t.take(",") {
			return t.take(")")
		}
	}
}

// Only a direct, unconditional CREATE TABLE can supply positive local evidence.
// Inheritance, partitioning, LIKE, AS and unfamiliar forms require a fresh check.
func declaredColumns(t scriptTokens) map[string]string {
	if !t.take("(") {
		return nil
	}
	types := make(map[string]string)
	for {
		name := t.indexIdent()
		if name == "" || types[name] != "" || len(t) == 0 || !reBuiltinType.MatchString(t[0]) {
			return nil
		}
		types[name] = t[0]
		t = t[1:]
		if !t.take(",") {
			break
		}
	}
	if !t.take(")") || len(t) != 0 {
		return nil
	}
	return types
}

// A successful script-local proof supersedes the pre-migration catalog.
// Rollback already restores the list of preceding catalog changes.
func (s waitState) indexTarget(t scriptTokens) (*indexBuild, string) {
	b := t.indexBuild()
	if b == nil {
		return nil, ""
	}
	// Tables, views, sequences and indexes share one namespace. An earlier
	// statement may already have taken the name, even in a connected review.
	name := scriptRelation{b.schema, b.name}
	if b.name != "" && (b.name == b.table || s.changed(name, "")&(staleColumns|staleIndexes) != 0) {
		return nil, "Check the index name. It may already be in use in this schema."
	}
	if !b.concurrent {
		return nil, ""
	}
	if b.schema == "" && (s.pathChanged || s.tempShadow(b.table)) {
		return nil, "Qualify the target with its schema before checking the index."
	}
	for i := len(s.changes) - 1; i >= 0; i-- {
		d := s.changes[i]
		if d.stale&staleColumns == 0 || !d.matches(b.scriptRelation) {
			continue
		}
		if d.scriptRelation != b.scriptRelation || !b.complete || b.expression || d.columns == nil {
			return nil, "Check the table and index columns after the preceding change."
		}
		for pos, key := range b.keys {
			if d.columns[key] == "" {
				return nil, "An index column is absent from the earlier table definition."
			}
			// Of the simple built-ins accepted by declaredColumns, json
			// lacks a default B-tree class. jsonb has one.
			if pos < b.nkeys && d.columns[key] == "json" {
				return nil, "The json type has no default btree operator class."
			}
		}
		return nil, ""
	}
	return b, ""
}

// Use the same row for the existence, kind, column and size checks. Keep
// catalog predicates parameterized, with exact case-sensitive name matching.
// Follow GetDefaultOpClass for ordinary scalar columns. Match an exact class
// or an implicit binary cast, resolving ties only with a single preferred
// type in the source category (e.g. varchar to text).
const indexStatsSQL = tableStatsSQL + `
  AND c.relkind IN ('r', 'm') AND c.relpersistence <> 't'
  AND $3::text[] <@ ARRAY (
      SELECT a.attname::text FROM pg_catalog.pg_attribute a
      WHERE a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
        AND a.attname::text = ANY ($3::text[])
        AND (a.attname::text <> ALL ($5::text[]) OR (
          SELECT count(*) = 1 OR count(*) FILTER (WHERE op.opcintype = a.atttypid) = 1
              OR count(*) FILTER (WHERE dst.typispreferred
                                  AND dst.typcategory = src.typcategory) = 1
          FROM pg_catalog.pg_opclass op
          JOIN pg_catalog.pg_am am ON am.oid = op.opcmethod
          JOIN pg_catalog.pg_type dst ON dst.oid = op.opcintype
          JOIN pg_catalog.pg_type src ON src.oid = a.atttypid
          WHERE am.amname = 'btree' AND op.opcdefault AND src.typtype <> 'd'
            AND (op.opcintype = a.atttypid OR EXISTS (
              SELECT 1 FROM pg_catalog.pg_cast x
              WHERE x.castsource = a.atttypid AND x.casttarget = op.opcintype
                AND x.castmethod = 'b' AND x.castcontext = 'i')))))
  AND NOT EXISTS (
      SELECT 1 FROM pg_catalog.pg_class other
      WHERE other.relnamespace = c.relnamespace AND other.relname = $4)`

func (ra *RiskAssessor) checkIndex(ctx context.Context, b *indexBuild, r *DDLRisk) (string, error) {
	if b == nil || !b.complete || b.expression {
		return "Verify the complete index definition and its dependencies before building.", nil
	}
	if b.schema == "" {
		return "Qualify the target with its schema before checking the index.", nil
	}
	row := ra.catalog().QueryRow(ctx, indexStatsSQL, b.table, b.schema, b.keys, b.name,
		b.keys[:b.nkeys])
	err := row.Scan(&r.EstimatedRows, &r.TableSizeBytes)
	if errors.Is(err, pgx.ErrNoRows) {
		return "Check the table, columns, default btree operator classes and index name. " +
			"A partitioned parent cannot be indexed concurrently.", nil
	}
	if err != nil {
		return "The index target could not be checked. Retry the catalog read.", err
	}
	r.Measured.TableStats = true
	r.StatsKnown = r.EstimatedRows >= 0
	return "", nil
}
