package executor

import (
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/recommendation"
)

// ErrRollbackMismatch refuses a CREATE INDEX whose rollback would drop a
// different index than the one created.
var ErrRollbackMismatch = errors.New("rollback does not drop the index being created")

func isIndexCreation(sql string) bool {
	normalized := strings.ToUpper(normalizeSQLText(sql))
	return strings.HasPrefix(normalized, "CREATE INDEX ") ||
		strings.HasPrefix(normalized, "CREATE UNIQUE INDEX ")
}

// The statement parser, not the reporting label, identifies the forward
// operation. Never give a conditional/no-op or anonymous build drop rights.
func checkIndexRollback(sql, rollbackSQL string) error {
	if strings.TrimSpace(rollbackSQL) == "" {
		return nil
	}
	schema, _, name, conditional, parsed := parsedIndex(sql)
	if !parsed && !isIndexCreation(sql) {
		return nil
	}
	if !parsed || name == "" || conditional || schema == "" {
		return fmt.Errorf("%w: require a named, unconditional, schema-bound index",
			ErrRollbackMismatch)
	}
	if recommendation.InverseDropsCreatedIndex(sql, rollbackSQL) {
		return nil
	}
	return ErrRollbackMismatch
}

// Pin an accepted bare DROP to the schema of the actual table.
func boundIndexInverse(sql, inverse string) string {
	schema, _, name, _, ok := parsedIndex(sql)
	if ok && inverse != "" {
		return "DROP INDEX CONCURRENTLY IF EXISTS " + pgx.Identifier{schema, name}.Sanitize()
	}
	return inverse
}
