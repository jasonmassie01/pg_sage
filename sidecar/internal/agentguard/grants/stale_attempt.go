package grants

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/executor"
)

// StaleRevokeAfter is how long an open guard_revoke attempt may stay open
// before a later revoke of its principal settles it: far past any live
// revoke's start-to-commit window, so it never ends a running one.
const StaleRevokeAfter = 5 * time.Minute

// staleRevokeSQL finds the principal's one open guard_revoke attempt (the
// open-key index allows one) older than StaleRevokeAfter; FOR UPDATE waits
// for a live settlement and re-checks the state.
const staleRevokeSQL = `/* pg_sage guard_revoke v1 */
SELECT id FROM sage.execution_attempt
WHERE database_name = current_database() AND idempotency_key = $1
  AND effect_kind = 'guard_revoke' AND state = 'indeterminate'
  AND started_at < now() - make_interval(secs => $2)
FOR UPDATE`

// SettleStaleRevokes settles the principal's stale open guard_revoke
// attempt as failed, with a failed action. An agent attempt settles in its
// effect's own transaction, so an open one never committed: a crash, a
// lost connection or a cancelled commit left it, and it would refuse every
// later revoke and drift correction of the principal as indeterminate.
func SettleStaleRevokes(ctx context.Context, pool *pgxpool.Pool, principalID string) error {
	settled := false
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := lockGrants(ctx, tx, principalID); err != nil {
			return err
		}
		var attempt int64
		err := tx.QueryRow(ctx, staleRevokeSQL, executor.ActionTypeGuardRevoke+":"+principalID,
			StaleRevokeAfter.Seconds()).Scan(&attempt)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		settled = true
		return settleStale(ctx, tx, attempt, principalID)
	})
	if err != nil {
		return fmt.Errorf("grants: settling stale revoke attempts of %s: %w", principalID, err)
	}
	if settled {
		executor.RecordPoolOutcome(pool, executor.ActionTypeGuardRevoke, "failed")
	}
	return nil
}

func settleStale(ctx context.Context, tx pgx.Tx, attempt int64, principalID string) error {
	var action int64
	err := tx.QueryRow(ctx, `/* pg_sage guard_revoke v1 */
		INSERT INTO sage.action_log (action_type, sql_executed, outcome, principal_id,
			decision_id, before_state, after_state, measured_at)
		SELECT effect_kind, operation, 'failed', $2, decision_id, pre_state,
			jsonb_build_object('settled', 'stale attempt', 'attempt', id), now()
		FROM sage.execution_attempt WHERE id = $1 RETURNING id`,
		attempt, principalID).Scan(&action)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `/* pg_sage guard_revoke v1 */ UPDATE sage.execution_attempt
		SET state = 'failed', action_id = $2, settled_at = clock_timestamp()
		WHERE id = $1 AND state = 'indeterminate'`, attempt, action)
	return err
}
