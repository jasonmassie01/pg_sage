package executor

import (
	"context"
	"fmt"
)

// A cold process has no in-memory reservations. Look up open attempts through
// their partial index and recent completed actions through the time index,
// then use each action's recorded attempt ID to read its physical precondition.
// Never use SQL or a table label alone to decide a prior ANALYZE succeeded.
const analyzeHistorySQL = `/* pg_sage executor */
WITH target AS (
 SELECT COALESCE(NULLIF($1,''),current_database()) AS db,
        jsonb_build_object('database_oid',$2::bigint,'table_oid',$3::bigint) AS physical
), candidate AS (
 SELECT id,action_type,sql_executed,before_state,before_state->'execution_attempt_id' AS ref
 FROM sage.action_log
 WHERE $4::int>0 AND executed_at>now()-make_interval(mins=>$4::int)
    AND action_type IN ('analyze','create_statistics')
    AND database_id IS NOT DISTINCT FROM $5::bigint
), recent AS (
 SELECT x.id IS NOT NULL AND to_jsonb(x.id)=a.ref
    AND x.operation=a.sql_executed AND x.settled_at IS NOT NULL
    AND x.pre_state->'effect_target' @> t.physical
    AND a.before_state->'effect_target' @> t.physical
    AND CASE a.action_type
     WHEN 'analyze' THEN x.pre_state->'analyze_admission' @> t.physical
      AND a.before_state->'analyze_execution' @> jsonb_build_object(
       'verified',true,'before',t.physical,'after',t.physical)
     WHEN 'create_statistics' THEN x.pre_state#>'{effect_target,statistics}' @> t.physical
      AND jsonb_typeof(a.before_state->'created_statistics_oid')='number'
    END AS confirmed
 FROM candidate a CROSS JOIN target t
 LEFT JOIN sage.execution_attempt x ON x.action_id=a.id AND x.id=CASE
    WHEN jsonb_typeof(a.ref)='number' AND a.ref BETWEEN '1' AND '9223372036854775807'
    THEN a.ref::bigint END
 WHERE (x.id IS NULL OR (x.database_name=t.db AND x.state='recorded'))
    AND (x.pre_state->'effect_target' @> t.physical
      OR a.before_state->'effect_target' @> t.physical)
)
SELECT EXISTS (
 SELECT FROM sage.execution_attempt x CROSS JOIN target t
 WHERE x.database_name=t.db AND x.state IN ('indeterminate','executed_but_unrecorded')
   AND (x.pre_state->'analyze_admission' @> t.physical
     OR x.pre_state#>'{effect_target,statistics}' @> t.physical
     OR x.pre_state->'effect_target' @> (t.physical || '{"kind":"maintenance"}'::jsonb)
     OR (x.target_key='maintenance:'||$6::text AND
         COALESCE(x.pre_state#>>'{effect_target,table_oid}',
                  x.pre_state#>>'{analyze_admission,table_oid}','0')='0'))
), EXISTS(SELECT FROM recent), EXISTS(SELECT FROM recent WHERE confirmed IS NOT TRUE)`

// Preserve the database cause without putting connection details in policy evidence.
type analyzeHistoryError struct{ cause error }

func (analyzeHistoryError) Error() string {
	return "Cannot check ANALYZE execution history. Verify pg_sage schema and ledger access."
}

func (e analyzeHistoryError) Unwrap() []error { return []error{errAnalyzeGuard, e.cause} }

func (e *Executor) analyzeHistory(ctx context.Context, a analyzeAdmission, minutes int) error {
	if e.pool == nil {
		return fmt.Errorf("%w: no database for ANALYZE execution history", errAnalyzeGuard)
	}
	var open, recent, uncertain bool
	err := e.pool.QueryRow(ctx, analyzeHistorySQL, e.databaseName, int64(a.Database),
		int64(a.Relation), minutes, e.databaseIDValue(), a.Name).Scan(&open, &recent, &uncertain)
	switch {
	case err != nil:
		return analyzeHistoryError{err}
	case open || uncertain:
		return earlierAttemptRefusal(fmt.Errorf("%w: reconcile this table before retrying ANALYZE: %w",
			errAnalyzeGuard, ErrIndeterminate))
	case recent:
		return fmt.Errorf("%w: this table is in cooldown for %d minutes", errAnalyzeGuard, minutes)
	default:
		return nil
	}
}
