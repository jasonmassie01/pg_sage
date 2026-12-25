package autonomy

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/extschema"
	"github.com/pg-sage/sidecar/internal/workload"
)

// Only clone-family activity needs statement history here.
// maxStatements bounds the statements read per cycle (pg_stat_statements.max
// defaults to 5000).
const maxStatements = 10000

type statementRow struct {
	Query string
}

// statementIndex tracks names for schema activity. Unreadable history is
// never evidence that nothing uses a schema. The unavailable field
// then says why.
type statementIndex struct {
	known       bool
	unavailable error
	targets     map[string]bool
	schemas     map[string]bool
}

func (i statementIndex) mentionsSchema(schema string) bool {
	return i.schemas[strings.ToLower(schema)]
}

const identifierPattern = `(?:"(?:[^"]|"")+"|[A-Za-z_][A-Za-z0-9_$]*)`

var (
	identifierRE    = regexp.MustCompile(identifierPattern)
	qualifiedNameRE = regexp.MustCompile(identifierPattern +
		`(?:\s*\.\s*` + identifierPattern + `)+`)
)

// qualifiedNames returns every adjacent pair of a dotted name in query,
// lower-cased with quotes removed ("a.b.c" yields a.b and b.c).
func qualifiedNames(query string) []string {
	var names []string
	for _, chain := range qualifiedNameRE.FindAllString(query, -1) {
		parts := identifierRE.FindAllString(chain, -1)
		for i := 0; i+1 < len(parts); i++ {
			names = append(names, normalizeIdentifier(parts[i])+"."+
				normalizeIdentifier(parts[i+1]))
		}
	}
	return names
}

func normalizeIdentifier(identifier string) string {
	if strings.HasPrefix(identifier, `"`) {
		identifier = strings.ReplaceAll(identifier[1:len(identifier)-1], `""`, `"`)
	}
	return strings.ToLower(identifier)
}

// indexStatements builds the index from rows in descending call order.
func indexStatements(rows []statementRow) statementIndex {
	index := statementIndex{known: true, targets: map[string]bool{},
		schemas: map[string]bool{}}
	for _, row := range rows {
		for _, name := range qualifiedNames(row.Query) {
			if index.targets[name] {
				continue
			}
			schema, _, _ := strings.Cut(name, ".")
			index.schemas[schema] = true
			index.targets[name] = true
		}
	}
	return index
}

// loadStatementIndex reads this database's statements once. A missing or
// unloaded pg_stat_statements means there are no statements to see (known,
// empty); a statement history we may not read is unknown.
func loadStatementIndex(ctx context.Context, pool *pgxpool.Pool) (statementIndex, error) {
	rel, err := extschema.StatementsRel(ctx, pool, "pg_stat_statements")
	if err != nil {
		return statementsUnavailable(err)
	}
	rows, err := pool.Query(ctx, statementsSQL(rel), maxStatements)
	if err != nil {
		return statementsUnavailable(err)
	}
	defer rows.Close()
	statements := make([]statementRow, 0)
	for rows.Next() {
		var row statementRow
		var query *string
		if err := rows.Scan(&query); err != nil {
			return statementIndex{}, fmt.Errorf("scan pg_stat_statements: %w", err)
		}
		if query != nil {
			row.Query = *query
			statements = append(statements, row)
		}
	}
	if err := rows.Err(); err != nil {
		return statementsUnavailable(err)
	}
	return indexStatements(statements), nil
}

func statementsUnavailable(err error) (statementIndex, error) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "42P01", "42883", "55000": // not installed, not loaded
			return indexStatements(nil), nil
		case "42501": // not allowed to read: unknown, and why
			return statementIndex{unavailable: fmt.Errorf("read pg_stat_statements: %w",
				err)}, nil
		}
	}
	return statementIndex{}, fmt.Errorf("read pg_stat_statements: %w", err)
}

// statementsSQL keeps workload statements (internal/workload): pg_sage is
// tracked by pg_stat_statements (perf v1.8.3) and must not cite its own
// reads, nor an EXPLAIN or VACUUM of the table, as related queries.
// rel is the qualified pg_stat_statements view.
func statementsSQL(rel string) string {
	return `/* pg_sage */
SELECT query FROM ` + rel + `
WHERE queryid IS NOT NULL
  AND dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
  AND ` + workload.AdviceSQL("query") + `
ORDER BY calls DESC LIMIT $1`
}
