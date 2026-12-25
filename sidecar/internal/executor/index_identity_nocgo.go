//go:build !cgo

package executor

import (
	"regexp"
	"strings"

	"github.com/pg-sage/sidecar/internal/optimizer"
)

var indexHeader = regexp.MustCompile(
	`(?i)^CREATE (UNIQUE )?INDEX (?:CONCURRENTLY )?(IF NOT EXISTS )?`)

func parsedIndex(sql string) (schema, table, name string, conditional, ok bool) {
	spec, err := optimizer.ParseIndexDDL(sql)
	header := indexHeader.FindStringSubmatch(normalizeSQLText(sql))
	if err != nil || len(header) != 3 {
		return
	}
	return spec.TableSchema, spec.TableName, spec.Name, header[2] != "", true
}

// Without libpg_query, only simplify unquoted definitions. Quoted text
// requires byte equality after the anchored execution modifier prefix.
func sameIndexDefinition(a, b string) bool {
	x, y := conservativeIndexDef(a), conservativeIndexDef(b)
	return x != "" && x == y
}

func conservativeIndexDef(sql string) string {
	sql = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(sql), ";"))
	if strings.ContainsAny(sql, "$;") || hasSQLComment(sql) {
		return ""
	}
	if !strings.ContainsAny(sql, "'\"") {
		sql = strings.ToUpper(normalizeSQLText(sql))
	}
	if !indexHeader.MatchString(sql) {
		return ""
	}
	return indexHeader.ReplaceAllString(sql, "CREATE ${1}INDEX ")
}
