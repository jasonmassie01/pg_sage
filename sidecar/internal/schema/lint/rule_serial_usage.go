package lint

import (
	"context"
	"fmt"
	"time"

	"github.com/pg-sage/sidecar/internal/catalogread"
)

type ruleSerialUsage struct{}

func (r *ruleSerialUsage) ID() string       { return "lint_serial_usage" }
func (r *ruleSerialUsage) Name() string     { return "Legacy Serial Column" }
func (r *ruleSerialUsage) Severity() string { return "info" }
func (r *ruleSerialUsage) Category() string { return "convention" }

// Match pg_get_serial_sequence's pg_depend lookup once for the whole catalog.
// More than one sequence can be owned by a column. Keep the original name
// lookup on inaccessible schemas so a denied scan still fails, even for an
// ordinary column with no sequence. Failed rules keep their open findings.
const serialUsageSQL = `
SELECT /* pg_sage lint:serial_usage */ n.nspname, c.relname, a.attname
  FROM pg_catalog.pg_attribute a
  JOIN pg_catalog.pg_class c ON c.oid = a.attrelid
  JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
  LEFT JOIN (
      SELECT DISTINCT d.refobjid, d.refobjsubid
        FROM pg_catalog.pg_depend d
        JOIN pg_catalog.pg_class s ON s.oid = d.objid AND s.relkind = 'S'
       WHERE d.classid = 'pg_catalog.pg_class'::pg_catalog.regclass
         AND d.refclassid = 'pg_catalog.pg_class'::pg_catalog.regclass
         AND d.objsubid = 0
         AND d.deptype IN ('a', 'i')
  ) owned ON owned.refobjid = a.attrelid AND owned.refobjsubid = a.attnum
 WHERE a.attnum > 0
   AND NOT a.attisdropped
   AND c.relkind = 'r'
   AND n.nspname NOT IN (%s)
   AND a.attidentity = ''
   AND CASE WHEN pg_catalog.has_schema_privilege(n.oid, 'USAGE')
            THEN owned.refobjid IS NOT NULL
            ELSE pg_catalog.pg_get_serial_sequence(
                pg_catalog.quote_ident(n.nspname) || '.' || pg_catalog.quote_ident(c.relname),
                a.attname) IS NOT NULL
       END
 ORDER BY n.nspname, c.relname, a.attname`

func (r *ruleSerialUsage) Check(
	ctx context.Context, db catalogread.Querier, opts RuleOpts,
) ([]Finding, error) {
	query := fmt.Sprintf(serialUsageSQL, schemaExcludeSQL(opts.ExcludeSchemas))
	rows, err := db.Query(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("ruleSerialUsage query: %w", err)
	}
	defer rows.Close()

	return r.collect(rows)
}

func (r *ruleSerialUsage) collect(rows interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
},
) ([]Finding, error) {
	now := time.Now()
	var findings []Finding
	for rows.Next() {
		var schema, table, column string
		if err := rows.Scan(&schema, &table, &column); err != nil {
			return nil, fmt.Errorf("ruleSerialUsage scan: %w", err)
		}
		findings = append(findings, Finding{
			RuleID:   r.ID(),
			Schema:   schema,
			Table:    table,
			Column:   column,
			Severity: r.Severity(),
			Category: r.Category(),
			Description: fmt.Sprintf(
				"Column %s.%s.%s uses legacy serial type instead of identity",
				schema, table, column),
			Impact: "Serial columns use a separate sequence object with " +
				"looser ownership semantics. Identity columns (PG 10+) " +
				"are the SQL-standard replacement",
			Suggestion: "Migrate to GENERATED ALWAYS AS IDENTITY. " +
				"See https://wiki.postgresql.org/wiki/Don%%27t_Do_This" +
				"#Don.27t_use_serial",
			FirstSeen: now,
			LastSeen:  now,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ruleSerialUsage rows: %w", err)
	}
	return findings, nil
}
