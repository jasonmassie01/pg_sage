package backup

import (
	"context"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// CompareSQL is for manual use on an isolated restored copy only.
func CompareSQL(schema, table string) string {
	return "SELECT count(*) FROM " + pgx.Identifier{schema, table}.Sanitize() + ";"
}

func Comparison(ctx context.Context, p *pgxpool.Pool) ([]string, error) {
	rows, err := p.Query(ctx, `/* pg_sage */ SELECT n.nspname,c.relname
 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
 WHERE c.relkind='r' AND c.relpersistence='p' AND c.reltuples>=0 AND c.reltuples<10000000
 AND n.nspname NOT IN ('information_schema','sage') AND n.nspname !~ '^pg_'
 AND has_table_privilege(c.oid,'SELECT')
 ORDER BY c.relpages DESC,c.oid LIMIT 5`)
	if err != nil {
		return nil, fmt.Errorf("list comparable tables: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var schema, name string
		if err := rows.Scan(&schema, &name); err != nil {
			return nil, err
		}
		out = append(out, CompareSQL(schema, name))
	}
	return out, rows.Err()
}
