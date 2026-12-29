//go:build cgo

package workpack

import (
	"strings"

	pg "github.com/pganalyze/pg_query_go/v18"
)

// SQL may name dropped columns or objects outside a capped schema section.
// Scan even when schema.json claims completeness. Omit SQL if scanning fails
// or a gap could hide unexamined input (including a C string terminator).
func (ps *pseudonymizer) sqlText(s string) string {
	if strings.IndexByte(s, 0) >= 0 {
		return valueRedacted
	}
	scan, err := pg.Scan(s)
	if err != nil {
		return valueRedacted
	}
	syntax := dmlSyntax(s, scan.GetTokens())
	var b strings.Builder
	var prev pg.Token
	pos := 0
	for _, t := range scan.GetTokens() {
		start, end := int(t.Start), int(t.End)
		if start < pos || end <= start || end > len(s) || strings.TrimSpace(s[pos:start]) != "" {
			return valueRedacted
		}
		b.WriteString(s[pos:start])
		if keyword, ok := syntax[t]; ok {
			b.WriteString(keyword)
		} else {
			b.WriteString(ps.sqlToken(t, s[start:end], prev))
		}
		pos, prev = end, t.Token
	}
	if strings.TrimSpace(s[pos:]) != "" {
		return valueRedacted
	}
	b.WriteString(s[pos:])
	return b.String()
}

// Return fixed spellings only for parser-confirmed syntax. The same tokens
// can also be relation, alias and column names, even in this statement.
// Leave partial, compound, and more complex forms to the conservative scanner.
func dmlSyntax(s string, tokens []*pg.ScanToken) map[*pg.ScanToken]string {
	for len(tokens) > 0 && isSQLComment(tokens[0]) {
		tokens = tokens[1:]
	}
	if len(tokens) == 0 {
		return nil
	}
	first := tokens[0]
	switch first.Token {
	case pg.Token_UPDATE, pg.Token_DELETE_P, pg.Token_INSERT:
	default:
		return nil
	}
	tree, err := pg.Parse(s, pg.ParseDefault)
	if err != nil || len(tree.GetStmts()) != 1 {
		return nil
	}
	stmt := tree.GetStmts()[0].GetStmt()
	switch {
	case first.Token == pg.Token_DELETE_P && stmt.GetDeleteStmt() != nil:
		return map[*pg.ScanToken]string{first: "DELETE"}
	case first.Token == pg.Token_INSERT && stmt.GetInsertStmt() != nil:
		return map[*pg.ScanToken]string{first: "INSERT"}
	case first.Token == pg.Token_UPDATE && stmt.GetUpdateStmt() != nil:
		out := map[*pg.ScanToken]string{first: "UPDATE"}
		if set := updateSetToken(stmt.GetUpdateStmt(), tokens); set != nil {
			out[set] = "SET"
		}
		return out
	}
	return nil
}

func isSQLComment(t *pg.ScanToken) bool {
	return t.Token == pg.Token_SQL_COMMENT || t.Token == pg.Token_C_COMMENT
}

// SET must be the token immediately before the first assignment target.
// PostgreSQL reports byte offsets for both scanner tokens and target locations.
func updateSetToken(stmt *pg.UpdateStmt, tokens []*pg.ScanToken) *pg.ScanToken {
	targets := stmt.GetTargetList()
	if len(targets) == 0 {
		return nil
	}
	loc := targets[0].GetResTarget().GetLocation()
	var prev *pg.ScanToken
	for _, t := range tokens {
		if t.Start == loc && prev != nil && prev.Token == pg.Token_SET {
			return prev
		}
		if !isSQLComment(t) {
			prev = t
		}
	}
	return nil
}

// Unreserved keywords (e.g. name) may themselves identify columns. Keep
// reserved syntax and fixed index syntax, mask other unknown names.
func (ps *pseudonymizer) sqlToken(t *pg.ScanToken, raw string, prev pg.Token) string {
	switch t.Token {
	case pg.Token_SQL_COMMENT, pg.Token_C_COMMENT:
		return " "
	case pg.Token_UIDENT, pg.Token_USCONST, pg.Token_BCONST, pg.Token_XCONST:
		return "?"
	case pg.Token_SCONST:
		return "'?'"
	case pg.Token_INDEX:
		if prev == pg.Token_CREATE || prev == pg.Token_UNIQUE {
			return raw
		}
	case pg.Token_IDENT:
		if raw[0] == '"' {
			name, _ := quotedIdent(raw, 0)
			if alias, ok := ps.lookup(name); ok {
				return alias
			}
			return "?"
		}
		if prev == pg.Token_USING && raw == "btree" {
			return raw
		}
	default:
		if t.KeywordKind == pg.KeywordKind_NO_KEYWORD ||
			t.KeywordKind == pg.KeywordKind_RESERVED_KEYWORD && prev != pg.Token_ASCII_46 {
			return raw
		}
	}
	if alias, ok := ps.lookupBare(raw); ok {
		return alias
	}
	return "?"
}
