package executor

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/sqlident"
	"github.com/pg-sage/sidecar/internal/sqltoken"
)

// refuseUnboundRemnant refuses an approved CREATE INDEX whose name is
// held by an INVALID index. pg_sage's own failed builds are cleaned up by
// the remnant handler, bound to the OID they registered; an INVALID index
// it cannot bind may be another session's build still running, so it is
// never dropped by name here (executor-05).
func (e *Executor) refuseUnboundRemnant(ctx context.Context, sql string) error {
	schemaName, name, ok := createIndexName(sql)
	if !ok {
		return nil
	}
	qualified := pgx.Identifier{schemaName, name}.Sanitize()
	var invalid bool
	err := e.pool.QueryRow(ctx, `/* pg_sage executor */ SELECT EXISTS (
		SELECT 1 FROM pg_index i WHERE i.indexrelid = to_regclass($1)
		   AND NOT i.indisvalid)`, qualified).Scan(&invalid)
	if err != nil {
		return fmt.Errorf("check for an INVALID index named %s: %w", qualified, err)
	}
	if invalid {
		if cleaned, err := e.retryOwnRemnant(ctx, sql, qualified); err != nil || cleaned {
			return err
		}
		return fmt.Errorf("index %s already exists and is INVALID (a failed build's "+
			"remnant, or a build still running); confirm no build is running, drop it with "+
			"DROP INDEX CONCURRENTLY IF EXISTS %s, then approve again", qualified, qualified)
	}
	return nil
}

// createIndexName is the schema (public when unqualified) and name of the
// index a CREATE INDEX statement creates, PostgreSQL's generated name for an
// unnamed one; ok is false when the statement does not tell.
func createIndexName(sql string) (string, string, bool) {
	if schema, _, index, _, parsed := parsedIndex(sql); parsed && schema != "" && index != "" {
		return schema, index, true
	}
	schemaName, tableName, cols, ok := parseCreateIndexTarget(sql)
	name := createIndexIdentifier(sql)
	if name == "" && ok {
		name = defaultIndexName(tableName, cols)
	}
	if !ok || name == "" {
		return "", "", false
	}
	if schemaName == "" {
		schemaName = "public"
	}
	return schemaName, name, true
}

// defaultIndexName mirrors PostgreSQL's generated name for an unnamed
// CREATE INDEX (<table>_<columns>_idx) when it fits in NAMEDATALEN; longer
// names are truncated by the server and are not guessed here.
func defaultIndexName(table string, cols []string) string {
	name := table + "_" + strings.Join(cols, "_") + "_idx"
	if len(name) > 63 {
		return ""
	}
	return name
}

// createIndexIdentifier returns the index name of a CREATE INDEX statement
// as PostgreSQL stores it: quoted names keep their case, bare names fold to
// lower case.
func createIndexIdentifier(sql string) string {
	for _, t := range sqltoken.Tokenize(sql) {
		if !t.Ident {
			return ""
		}
		if t.Quoted {
			return t.Text
		}
		switch t.Text {
		case "create", "unique", "index", "concurrently", "if", "not", "exists":
			continue
		case "on":
			return ""
		default:
			return t.Text
		}
	}
	return ""
}

func parseCreateIndexTarget(sql string) (string, string, []string, bool) {
	schemaName, tableName, afterOn, openParen, ok := createIndexOn(sql)
	if !ok {
		return "", "", nil, false
	}
	closeParen := matchingCloseParen(afterOn, openParen)
	if closeParen < 0 {
		return "", "", nil, false
	}
	cols := normalizeIndexColumns(afterOn[openParen+1 : closeParen])
	if len(cols) == 0 {
		return "", "", nil, false
	}
	return schemaName, tableName, cols, true
}

// createIndexOn is the schema ("" when unqualified) and table of a
// CREATE INDEX, with the text after ON and where its key list opens; it
// reads expression indexes too.
func createIndexOn(sql string) (string, string, string, int, bool) {
	tokens := sqltoken.Tokenize(sql)
	var start, end, open int
	for _, t := range tokens {
		if start == 0 {
			if !t.Quoted && t.Text == "on" {
				start = t.End
			}
			continue
		}
		if t.Quoted {
			continue
		}
		if t.Text == "only" && strings.TrimSpace(sql[start:t.Start]) == "" {
			start = t.End
		}
		if t.Text == "using" && end == 0 {
			end = t.Start
		}
		if t.Text == "(" {
			open = t.Start
			break
		}
	}
	if start == 0 || open <= start {
		return "", "", "", 0, false
	}
	if end == 0 {
		end = open
	}
	if end <= start {
		return "", "", "", 0, false
	}
	afterOn, openParen := sql[start:], open-start
	tableSpec := strings.TrimSpace(sql[start:end])
	parts := splitQualifiedIdentifier(tableSpec)
	switch {
	case tableSpec == "" || len(parts) > 2:
		return "", "", "", 0, false
	case len(parts) == 1:
		return "", parts[0], afterOn, openParen, true
	}
	return parts[0], parts[1], afterOn, openParen, true
}

func matchingCloseParen(s string, open int) int {
	depth := 0
	inQuote := false
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '"':
			inQuote = !inQuote
		case '(':
			if !inQuote {
				depth++
			}
		case ')':
			if !inQuote {
				depth--
				if depth == 0 {
					return i
				}
			}
		}
	}
	return -1
}

func normalizeIndexColumns(s string) []string {
	parts := splitTopLevelCSV(s)
	cols := make([]string, 0, len(parts))
	for _, part := range parts {
		col := strings.TrimSpace(part)
		if col == "" || strings.ContainsAny(col, "()") {
			continue
		}
		tokens := sqltoken.Tokenize(col)
		if len(tokens) == 0 || !tokens[0].Ident {
			continue
		}
		cols = append(cols, tokens[0].Text)
	}
	return cols
}

func splitTopLevelCSV(s string) []string {
	var parts []string
	depth := 0
	inQuote := false
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			inQuote = !inQuote
		case '(':
			if !inQuote {
				depth++
			}
		case ')':
			if !inQuote {
				depth--
			}
		case ',':
			if !inQuote && depth == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	parts = append(parts, s[start:])
	return parts
}

func splitQualifiedIdentifier(s string) []string {
	var parts []string
	inQuote := false
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			inQuote = !inQuote
		case '.':
			if !inQuote {
				parts = append(parts, sqlident.Unquote(strings.TrimSpace(s[start:i])))
				start = i + 1
			}
		}
	}
	parts = append(parts, sqlident.Unquote(strings.TrimSpace(s[start:])))
	return parts
}
