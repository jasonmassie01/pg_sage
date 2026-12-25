package store

import (
	"context"
	"testing"
)

// Invalid claims fail closed before touching the database. The positive,
// stale and aborted transaction cases use real PostgreSQL in executor.
func TestClaimApprovedRecoveryRejectsInvalidCardBeforeDB(t *testing.T) {
	ctx := context.Background()
	var s ActionStore
	source := int64(94)
	for _, card := range []QueuedAction{
		{},
		{RevertsActionID: &source, Status: "approved"},
		{RevertsActionID: &source, Status: "expired"},
	} {
		if ok, err := s.ClaimApprovedRecovery(ctx, card, source); ok || err != nil {
			t.Fatalf("invalid card: claimed=%v err=%v", ok, err)
		}
	}
	if ok, err := ClaimApprovedRecoveryTx(ctx, nil, QueuedAction{}, 0); ok || err != nil {
		t.Fatalf("missing transaction: claimed=%v err=%v", ok, err)
	}
}
