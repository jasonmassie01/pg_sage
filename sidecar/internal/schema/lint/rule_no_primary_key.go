package lint

import (
	"context"
	"fmt"
	"time"

	"github.com/pg-sage/sidecar/internal/catalogread"
)

type ruleNoPrimaryKey struct{}

func (r *ruleNoPrimaryKey) ID() string       { return "lint_no_primary_key" }
func (r *ruleNoPrimaryKey) Name() string     { return "No Primary Key" }
func (r *ruleNoPrimaryKey) Severity() string { return "warning" }
func (r *ruleNoPrimaryKey) Category() string { return "schema_design" }

// A usable row key can also be a plain, immediate, unique NOT NULL index.
func (r *ruleNoPrimaryKey) Check(
	ctx context.Context, db catalogread.Querier, opts RuleOpts,
) ([]Finding, error) {
	excludeList := schemaExcludeSQL(opts.ExcludeSchemas)
	query := fmt.Sprintf(`
		SELECT n.nspname, c.relname, c.reltuples::bigint AS est_rows
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind IN ('r','p') AND NOT c.relispartition
          AND c.relpersistence <> 't'
          AND n.nspname NOT IN (%s)
          AND c.reltuples >= $1
          AND NOT EXISTS (
            SELECT FROM pg_catalog.pg_index ix
            WHERE ix.indrelid=c.oid AND ix.indisvalid AND ix.indisready
              AND ix.indisunique AND ix.indimmediate
              AND ix.indpred IS NULL AND ix.indexprs IS NULL
              AND NOT EXISTS (
                SELECT FROM generate_series(0,ix.indnkeyatts-1) k
                LEFT JOIN pg_catalog.pg_attribute a ON a.attrelid=c.oid
                 AND a.attnum=ix.indkey[k] AND NOT a.attisdropped
                WHERE a.attnotnull IS NOT TRUE
              )
          )
        ORDER BY c.reltuples DESC`, excludeList)

	rows, err := db.Query(ctx, query, opts.MinTableRows)
	if err != nil {
		return nil, fmt.Errorf("ruleNoPrimaryKey query: %w", err)
	}
	defer rows.Close()

	return r.collect(rows)
}

func (r *ruleNoPrimaryKey) collect(rows interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
},
) ([]Finding, error) {
	now := time.Now()
	var findings []Finding
	for rows.Next() {
		var schema, table string
		var estRows int64
		if err := rows.Scan(&schema, &table, &estRows); err != nil {
			return nil, fmt.Errorf("ruleNoPrimaryKey scan: %w", err)
		}
		findings = append(findings, Finding{
			RuleID:   r.ID(),
			Schema:   schema,
			Table:    table,
			Severity: r.Severity(),
			Category: r.Category(),
			Description: fmt.Sprintf(
				"Table %s.%s has no reliable row key (~%d rows)", schema, table, estRows),
			Impact: "Without a stable row key it is harder to update a single row " +
				"or publish updates through logical replication.",
			Suggestion: "Check for nulls and duplicates before choosing a primary key.",
			FirstSeen:  now,
			LastSeen:   now,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ruleNoPrimaryKey rows: %w", err)
	}
	return findings, nil
}
