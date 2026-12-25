//go:build cgo

package executor

import "github.com/pg-sage/sidecar/internal/sqlast"

func parsedIndex(sql string) (schema, table, name string, conditional, ok bool) {
	return sqlast.IndexIdentity(sql)
}

func sameIndexDefinition(a, b string) bool {
	return sqlast.SameIndex(a, b)
}
