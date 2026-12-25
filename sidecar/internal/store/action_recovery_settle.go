package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

type recoveryReceipt struct {
	proposal      []byte
	operation     string
	matchesSource bool
}

// SettleConfirmedRecoveryTx records the catalog-confirmed inverse and its
// exact approval if one exists. The caller holds the source action lock.
// Any mismatch aborts the whole settlement, including the source update.
func SettleConfirmedRecoveryTx(ctx context.Context, tx pgx.Tx, source int64) error {
	rows, err := tx.Query(ctx, `/* pg_sage */
 UPDATE sage.execution_attempt AS x SET state='recorded',action_id=$1,settled_at=clock_timestamp()
 FROM sage.action_log a
 WHERE a.id=$1 AND x.source_action_id=a.id AND x.effect_kind='recovery'
 AND x.state IN ('indeterminate','executed_but_unrecorded')
 RETURNING x.pre_state->'proposal', x.operation, COALESCE(
    a.sql_executed=x.pre_state->>'source_sql'
    AND a.rollback_sql=x.pre_state->>'stored_inverse',false)`, source)
	if err != nil {
		return fmt.Errorf("confirm recovery of action %d: %w", source, err)
	}
	r, err := pgx.CollectExactlyOneRow(rows, func(row pgx.CollectableRow) (recoveryReceipt, error) {
		var r recoveryReceipt
		err := row.Scan(&r.proposal, &r.operation, &r.matchesSource)
		return r, err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // Older actions and interruptions before an attempt have no receipt.
	}
	if err != nil {
		return fmt.Errorf("read single recovery of action %d: %w", source, err)
	}
	if r.proposal == nil {
		return nil // No card was involved in this recovery.
	}
	return settleRecoveryCard(ctx, tx, source, r)
}

// Confirmation grants no new authority. The card may have expired since the
// approved effect. Never infer its identity from the SQL or finding alone.
func settleRecoveryCard(ctx context.Context, tx pgx.Tx, source int64, r recoveryReceipt) error {
	var ref ProposalRef
	if err := json.Unmarshal(r.proposal, &ref); err != nil {
		return fmt.Errorf("decode recovery card for action %d: %w", source, err)
	}
	if !r.matchesSource || ref.Kind != "recovery" || ref.ID != source || ref.QueueID <= 0 {
		return fmt.Errorf("recovery source changed for action %d", source)
	}
	card, err := scanQueuedAction(tx.QueryRow(ctx, queuedActionSelectSQL+`
 WHERE q.id=$1 AND q.decided_by>0 AND q.action_log_id IS NULL
 AND q.status IN ('approved','indeterminate','executed_but_unrecorded')
 FOR UPDATE`, ref.QueueID))
	if err != nil {
		return fmt.Errorf("lock recovery approval %d: %w", ref.QueueID, err)
	}
	if card.ProposalRef() != ref || card.ProposedSQL != r.operation {
		return fmt.Errorf("inspect changed recovery approval %d before settling", ref.QueueID)
	}
	tag, err := tx.Exec(ctx, `/* pg_sage */ UPDATE sage.action_queue
 SET status='executed',holds_change_slot=false,verification_status='verified',action_log_id=$2,
     last_attempt_at=now(),cooldown_until=NULL,reason='Recovery confirmed in the catalog.'
 WHERE id=$1 AND status=$3`, ref.QueueID, source, card.Status)
	if err != nil {
		return fmt.Errorf("settle recovery approval %d: %w", ref.QueueID, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("recovery approval %d did not settle", ref.QueueID)
	}
	return nil
}
