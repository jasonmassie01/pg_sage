package executor

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Recovery requires a failed action for this exact statement, the OIDs of both
// objects and the qualified name. Legacy or unbound records authorize nothing.
const failedRemnantSQL = `/* pg_sage executor */
 SELECT i.indexrelid::bigint, i.indrelid::bigint
 FROM pg_catalog.pg_index i
 WHERE i.indexrelid=to_regclass($1) AND NOT i.indisvalid AND EXISTS (
    SELECT 1 FROM sage.action_log a
    WHERE a.sql_executed COLLATE "C" = $2 AND a.outcome='failed'
      AND a.before_state->'remnant_cleanup'->'indexes' @>
        jsonb_build_array(jsonb_build_object('name',$1::text,'oid',i.indexrelid::bigint,
          'table_oid',i.indrelid::bigint,'outcome','remnant_cleanup_failed'))
 )`

func (e *Executor) retryOwnRemnant(ctx context.Context, sql, name string) (bool, error) {
	c := remnantCandidate{Index: name}
	err := e.pool.QueryRow(ctx, failedRemnantSQL, name, sql).Scan(&c.OID, &c.TableOID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read prior cleanup of %s: %w", name, err)
	}
	if err = e.stopRefusal(ctx); err != nil {
		return false, err
	}
	result := e.remnantRunFor(sql).dropRemnant(ctx, c)
	switch result.Outcome {
	case remnantGone, remnantDropped:
		return true, nil
	case remnantCleanupFailed:
		return false, fmt.Errorf("cleanup of %s failed: %s", name, result.Error)
	}
	return false, nil
}
