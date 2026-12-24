package agentask

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/apppath"
)

type Index struct {
	Schema  string
	Table   string
	Columns []string
}

func (i Index) Render() Proposal {
	table := pgx.Identifier{i.Schema, i.Table}.Sanitize()
	cols := make([]string, len(i.Columns))
	for n, col := range i.Columns {
		cols[n] = pgx.Identifier{col}.Sanitize()
	}
	keys := strings.Join(cols, ", ")
	code := sha256.Sum256([]byte(table + "(" + keys + ")"))
	name := fmt.Sprintf("sage_ask_%x", code[:10])
	return Proposal{
		Kind: "create_index_concurrently", Feature: "index", Target: i.Schema + "." + i.Table,
		SQL:   "CREATE INDEX CONCURRENTLY " + name + " ON " + table + " (" + keys + ")",
		Undo:  "DROP INDEX CONCURRENTLY " + pgx.Identifier{i.Schema, name}.Sanitize(),
		Title: "a new index on " + table + " (" + keys + ")",
	}
}

func (s Submission) prepare(ctx context.Context) (Proposal, error) {
	if s.Ask.Kind != "add_index" {
		if s.Existing == nil {
			return Proposal{}, invalid("Choose an open issue with one change.")
		}
		return s.Existing(ctx, s.Ask)
	}
	idx, err := Parse(s.Ask.DDL)
	if err != nil {
		return Proposal{}, err
	}
	if err = idx.resolve(ctx, s); err != nil {
		return Proposal{}, err
	}
	covered, err := idx.covered(ctx, s)
	if err != nil {
		return Proposal{}, err
	}
	if covered != "" {
		return Proposal{Title: "Index " + covered + " already covers these columns."}, nil
	}
	p := idx.Render()
	p.Title = s.Name + " wants " + p.Title
	return p, nil
}

const resolveTable = `SELECT n.nspname,
 ARRAY(SELECT attname::text FROM pg_catalog.pg_attribute a
 WHERE a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped)
 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace
 WHERE n.nspname=ANY($1::text[]) AND c.relname=$2 AND c.relkind='r'
 AND n.nspname NOT IN ('sage','information_schema') AND left(n.nspname,3)<>'pg_'
 ORDER BY n.nspname`

func (i *Index) resolve(ctx context.Context, s Submission) error {
	path := []string{i.Schema}
	if i.Schema == "" {
		var err error
		path, err = apppath.Read(ctx, s.Pool)
		if err != nil {
			return err
		}
	}
	rows, err := s.Pool.Query(ctx, resolveTable, path, i.Table)
	if err != nil {
		return fmt.Errorf("look up the requested table: %w", err)
	}
	defer rows.Close()
	var schemas, cols []string
	for rows.Next() {
		var schema string
		if err := rows.Scan(&schema, &cols); err != nil {
			return err
		}
		schemas = append(schemas, schema)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(schemas) == 0 {
		return invalid("Choose an existing application table.")
	}
	if len(schemas) > 1 {
		return invalid("Specify a schema from " + strings.Join(schemas, ", ") + ".")
	}
	i.Schema = schemas[0]
	for n, key := range i.Columns {
		if !slices.Contains(cols, key) || slices.Contains(i.Columns[:n], key) {
			return invalid("Name each existing column once.")
		}
	}
	return nil
}

// Only claim equivalent coverage for valid, ready, unconditional simple
// B-trees with the default operator class and column collation.
const coveredSQL = `SELECT i.relname FROM pg_catalog.pg_index x
 JOIN pg_catalog.pg_class i ON i.oid=x.indexrelid
 JOIN pg_catalog.pg_am m ON m.oid=i.relam
 WHERE x.indrelid=pg_catalog.to_regclass($1)
 AND m.amname='btree' AND x.indisvalid AND x.indisready AND x.indislive
 AND x.indpred IS NULL AND x.indnkeyatts>=cardinality($2::text[])
 AND ARRAY(SELECT a.attname::text
 FROM generate_series(0,cardinality($2::text[])-1) g
 JOIN pg_catalog.pg_attribute a ON a.attrelid=x.indrelid AND a.attnum=x.indkey[g]
 JOIN pg_catalog.pg_opclass op ON op.oid=x.indclass[g]
 WHERE op.opcdefault AND x.indcollation[g]=a.attcollation AND x.indoption[g]=0
 ORDER BY g)=$2::text[] ORDER BY i.relname LIMIT 1`

func (i Index) covered(ctx context.Context, s Submission) (string, error) {
	var name string
	table := pgx.Identifier{i.Schema, i.Table}.Sanitize()
	err := s.Pool.QueryRow(ctx, coveredSQL, table, i.Columns).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return name, err
}
