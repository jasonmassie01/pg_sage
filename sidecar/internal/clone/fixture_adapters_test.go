package clone

import "context"

// Set up receipts at intermediate stages without a running provider.

const markDestroyingSQL = `/* pg_sage clone_receipt v1 */
UPDATE sage.clone_instances SET status = 'destroying', updated_at = now()
WHERE id = $1 AND status IN ('ready', 'destroying')
RETURNING ` + receiptColumns

// MarkDestroying records that the clone's teardown starts. A destroying
// receipt may be marked again: a teardown that failed is retried.
func (s *ReceiptStore) MarkDestroying(ctx context.Context, id int64) (Receipt, error) {
	return s.transition(ctx, id, StatusDestroying, markDestroyingSQL)
}

// MarkDestroyed closes the receipt once the provider destroyed the clone.
func (s *ReceiptStore) MarkDestroyed(ctx context.Context, id int64) (Receipt, error) {
	return s.transition(ctx, id, StatusDestroyed, markDestroyedSQL)
}
