package schema

import (
	"context"
	"fmt"
	"strings"
)

// Both calls share the step's transaction. PostgreSQL records two constant
// texts even when an upgrade has hundreds of different statements. Only
// compiled-in migration batches reach this path. Deferred concurrent indexes
// run separately, outside both a transaction and this DO block.
const bindStepSQL = `/* pg_sage schema step */
 SELECT pg_catalog.set_config('pg_sage.step_sql',$1,true)`

const executeStepSQL = `/* pg_sage schema step */
 DO $step$ BEGIN EXECUTE pg_catalog.current_setting('pg_sage.step_sql'); END $step$`

func execStepBatch(ctx context.Context, tx bootstrapDB, batch []string) error {
	sql := strings.Join(batch, ";")
	// On a trusted restart, expose the original data statements in
	// pg_stat_statements. A dynamic DO would look like unknown DDL. Require
	// the complete batch to survive the ledger's existing data-only filter.
	if l := ledgerFrom(ctx); l != nil && l.trusted && sql != "" &&
		dataStatements(migrationStep{sql: sql}) == sql {
		if _, err := tx.Exec(ctx, sql); err != nil {
			return fmt.Errorf("apply migration data: %w", err)
		}
		return nil
	}
	if _, err := tx.Exec(ctx, bindStepSQL, sql); err != nil {
		return fmt.Errorf("bind schema step: %w", err)
	}
	if _, err := tx.Exec(ctx, executeStepSQL); err != nil {
		return fmt.Errorf("apply schema step: %w", err)
	}
	return nil
}
