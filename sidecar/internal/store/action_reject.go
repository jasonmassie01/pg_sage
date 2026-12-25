package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/recommendation"
)

// RejectReviewedTx serializes a reviewed denial with any editor or other
// decision on the row. Verify may lock additional evidence in this transaction.
// Test expiry at the write, after any wait for the queue row or that evidence.
func RejectReviewedTx(ctx context.Context, tx pgx.Tx, ref ProposalRef, userID int,
	reason string, verify func(QueuedAction) error) error {
	if ref.QueueID <= 0 || ref.Digest == "" || verify == nil {
		return recommendation.ErrRevised
	}
	if tx == nil {
		return pgx.ErrTxClosed
	}
	a, err := scanQueuedAction(tx.QueryRow(ctx, queuedActionSelectSQL+`
		WHERE q.id = $1 AND q.status = 'pending' FOR UPDATE`, ref.QueueID))
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotPending
	}
	if err != nil {
		return fmt.Errorf("locking action %d for rejection: %w", ref.QueueID, err)
	}
	if ref != a.ProposalRef() {
		return recommendation.ErrRevised
	}
	if err := checkExpectedProposal(ctx, a); err != nil {
		return err
	}
	if err := verify(a); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `/* pg_sage */ UPDATE sage.action_queue
		SET status = 'rejected', decided_by = $1, decided_at = clock_timestamp(), reason = $2
		WHERE id = $3 AND status = 'pending' AND expires_at > clock_timestamp()`,
		userID, reason, ref.QueueID)
	if err != nil {
		return fmt.Errorf("rejecting reviewed action %d: %w", ref.QueueID, err)
	}
	if tag.RowsAffected() != 1 {
		return ErrNotPending
	}
	return nil
}
