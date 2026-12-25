package approvalcard

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/recommendation"
	"github.com/pg-sage/sidecar/internal/store"
)

// RejectTx checks the original card against the locked proposal. A backend
// signal also binds the pid and backend_start in its finding. Lock that row
// through commit so a reused pid cannot inherit another backend's decision.
func RejectTx(ctx context.Context, tx pgx.Tx, card Card, userID int, reason string) error {
	if card.CardHash == "" || card.QueueID != card.Reference.QueueID || card.Status != "pending" {
		return recommendation.ErrRevised
	}
	return store.RejectReviewedTx(ctx, tx, card.Reference, userID, reason,
		func(a store.QueuedAction) error {
			if !a.ProposedAt.Equal(card.ProposedAt) || isPlanStep(a) {
				return recommendation.ErrRevised
			}
			var finding *FindingRow
			if SignalsBackend(a) {
				finding = &FindingRow{}
				var detail []byte
				err := tx.QueryRow(ctx, `/* pg_sage */ SELECT detail FROM sage.findings
					WHERE id = $1 FOR SHARE`, a.FindingID).Scan(&detail)
				if errors.Is(err, pgx.ErrNoRows) {
					return recommendation.ErrRevised
				}
				if err != nil {
					return fmt.Errorf("locking signal evidence %d: %w", a.FindingID, err)
				}
				if err := decodeJSON(detail, &finding.Detail, "signal evidence"); err != nil {
					return err
				}
			}
			if cardHash(a, finding) != card.CardHash {
				return recommendation.ErrRevised
			}
			return nil
		})
}
