//go:build cgo

package migration

import (
	"strings"

	pg "github.com/pganalyze/pg_query_go/v18"

	"github.com/pg-sage/sidecar/internal/sqlident"
)

// The scanner supplies byte offsets and token boundaries. A keyword inside
// a quoted name, comment or literal cannot satisfy a production.
type reviewToken struct {
	raw        string
	start, end int
	ident      bool
}

func reviewTokens(sql string) ([]reviewToken, bool) {
	scan, err := pg.Scan(sql)
	if err != nil {
		return nil, false
	}
	var tokens []reviewToken
	for _, item := range scan.GetTokens() {
		switch item.GetToken() {
		case pg.Token_SQL_COMMENT, pg.Token_C_COMMENT:
			continue
		}
		start, end := int(item.GetStart()), int(item.GetEnd())
		if start < 0 || start >= end || end > len(sql) {
			return nil, false
		}
		token := reviewToken{raw: sql[start:end], start: start, end: end}
		token.ident = item.GetToken() == pg.Token_IDENT ||
			item.GetKeywordKind() == pg.KeywordKind_UNRESERVED_KEYWORD ||
			item.GetKeywordKind() == pg.KeywordKind_COL_NAME_KEYWORD
		tokens = append(tokens, token)
	}
	return tokens, len(tokens) > 0
}

type reviewCursor []reviewToken

func (c reviewCursor) peek() string {
	if len(c) == 0 {
		return ""
	}
	return strings.ToUpper(asciiOption(c[0].raw))
}

func (c *reviewCursor) take(keyword string) bool {
	if len(*c) == 0 || c.peek() != keyword {
		return false
	}
	*c = (*c)[1:]
	return true
}

func (c *reviewCursor) name() (string, bool) {
	if len(*c) == 0 || !(*c)[0].ident {
		return "", false
	}
	name := sqlident.Unquote((*c)[0].raw)
	if len(name) == 0 || len(name) > 63 {
		return "", false
	}
	*c = (*c)[1:]
	return name, true
}

// Never pass a translation to the executor. These rules describe the risk
// of a small, complete grammar subset that the native parser rejects.
func (m astMapper) reviewExtension() ([]DDLClassification, bool) {
	if m.major != 19 {
		return nil, false
	}
	tokens, ok := reviewTokens(m.stmt)
	if !ok {
		return nil, false
	}
	c := reviewCursor(tokens)
	switch c.peek() {
	case "REPACK":
		return m.repack(c[1:])
	case "INSERT":
		return m.conflictSelect(c)
	case "COPY":
		return m.copyJSON(c)
	}
	return nil, false
}

func (m astMapper) repack(c reviewCursor) ([]DDLClassification, bool) {
	options, ok := repackOptions(&c)
	if !ok {
		return nil, false
	}
	if len(c) == 0 || c.peek() == "USING" {
		if options["ANALYZE"] || options["CONCURRENTLY"] {
			return nil, false
		}
		if len(c) != 0 && (!c.take("USING") || !c.take("INDEX") || len(c) != 0) {
			return nil, false
		}
		rule := m.rule("ddl_repack_database", nil)
		rule.topLevelOnly = true
		return []DDLClassification{rule}, true
	}
	name, ok := c.name()
	if !ok {
		return nil, false
	}
	rv := &pg.RangeVar{Relname: name}
	if c.take(".") {
		rv.Schemaname = name
		if rv.Relname, ok = c.name(); !ok {
			return nil, false
		}
	}
	if !repackTail(c, options["ANALYZE"]) {
		return nil, false
	}
	id := "ddl_repack"
	if options["CONCURRENTLY"] {
		id = "ddl_repack_concurrent"
	}
	rule := m.rule(id, rv)
	rule.topLevelOnly = options["CONCURRENTLY"] || options["ANALYZE"]
	return []DDLClassification{rule}, true
}

func repackOptions(c *reviewCursor) (map[string]bool, bool) {
	opts := make(map[string]bool)
	if !c.take("(") {
		return opts, true
	}
	for {
		key := c.peek()
		if key != "VERBOSE" && key != "ANALYZE" && key != "ANALYSE" && key != "CONCURRENTLY" {
			return nil, false
		}
		c.take(key)
		if key == "ANALYSE" {
			key = "ANALYZE"
		}
		if _, used := opts[key]; used {
			return nil, false
		}
		switch {
		case c.take("FALSE"), c.take("OFF"), c.take("0"):
			opts[key] = false
		case c.take("TRUE"), c.take("ON"), c.take("1"), c.peek() == ",", c.peek() == ")":
			opts[key] = true
		default:
			return nil, false
		}
		if !c.take(",") {
			return opts, c.take(")")
		}
	}
}

func repackTail(c reviewCursor, analyze bool) bool {
	if analyze && c.take("(") {
		for {
			if _, ok := c.name(); !ok {
				return false
			}
			if !c.take(",") {
				break
			}
		}
		if !c.take(")") {
			return false
		}
	}
	if c.take("USING") {
		if !c.take("INDEX") {
			return false
		}
		if len(c) > 0 {
			if _, ok := c.name(); !ok {
				return false
			}
		}
	}
	return len(c) == 0
}
