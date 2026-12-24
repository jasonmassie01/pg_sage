package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/recommendation"
)

// SupersedeDropQuestion retires exactly the question whose evidence was
// checked. A newer proposal and a concurrent execution keep their receipts.
func (s *ActionStore) SupersedeDropQuestion(ctx context.Context, a QueuedAction) error {
	if a.Status != "pending" && a.Status != "approved" {
		return recommendation.ErrRevised
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		current, err := LockQueuedActionTx(ctx, tx, a.ID)
		if err != nil {
			return fmt.Errorf("lock drop question: %w", err)
		}
		if current.ProposalRef() != a.ProposalRef() || current.Status != a.Status {
			return recommendation.ErrRevised
		}
		if err := checkExpectedProposal(ctx, current); err != nil {
			return err
		}
		if a.RecommendationID != nil && a.RecommendationRevision != nil {
			err = recommendation.SupersedeDropTx(ctx, tx, *a.RecommendationID,
				*a.RecommendationRevision, a.ContentHash)
			if err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `/* pg_sage */ UPDATE sage.action_queue
        SET status='superseded', reason='changed_meanwhile' WHERE id=$1`, a.ID)
		return err
	})
}
