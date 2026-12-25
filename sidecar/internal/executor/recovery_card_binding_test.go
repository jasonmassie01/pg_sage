package executor

import (
	"context"
	"errors"
	"testing"

	"github.com/pg-sage/sidecar/internal/store"
)

// Model the interleaving deterministically. A second writer changes the
// inverse after the initial card check but before the executor reads the
// ledger for the final effect attempt. Both reads must bind the same SQL.
func TestReviewRecoveryRereadCannotReplaceApproval(t *testing.T) {
	f := newRestoreFixture(t, false)
	if err := SetEmergencyStop(f.ctx, f.pool, true, "fixture"); err != nil {
		t.Fatal(err)
	}
	f.monitor()
	if err := SetEmergencyStop(f.ctx, f.pool, false, "fixture"); err != nil {
		t.Fatal(err)
	}
	card := approveEffectCard(t, f.e, f.restoreCard(t), 1)
	ctx := context.WithValue(f.ctx, approvedProposalKey{}, card)
	cfg := RollbackMonitorConfig{recoveryAction: f.action}
	s, _, err := f.e.prepareRecovery(ctx, card.ProposedSQL, cfg)
	if err != nil || s.source != f.action || s.operation != card.ProposedSQL {
		t.Fatalf("original decision lost: %+v %v", s, err)
	}
	changed := card.ProposedSQL + " WHERE a > 5"
	if _, err = f.pool.Exec(ctx, `UPDATE sage.action_log SET rollback_sql=$1 WHERE id=$2`,
		changed, f.action); err != nil {
		t.Fatal(err)
	}
	if _, _, err = f.e.prepareRecovery(ctx, changed, cfg); !errors.Is(err, ErrRollbackMismatch) {
		t.Fatalf("replaced approved restore on re-read: %v", err)
	}
	if def := indexDef(t, f.ctx, f.pool, f.index); def != "" {
		t.Fatalf("unexpected effect during revalidation: %q", def)
	}
}

// Concurrent approvals are covered by TestReviewWithheldRestoreFromInterruptedMonitorHTTP.
// This comparison uses an immutable card and contains no shared state.
func TestReviewRevertChecksBoundActionAndInverse(t *testing.T) {
	id := int64(42)
	const drop = "DROP INDEX CONCURRENTLY public.owned"
	card := store.QueuedAction{ActionType: ActionTypeRevertAction, RevertsActionID: &id,
		IdentityKey: revertIdentityKey(id), ProposedSQL: drop}
	for _, tc := range []struct {
		action  int64
		inverse string
	}{
		{id + 1, drop}, {id, ""}, {id, "DROP INDEX CONCURRENTLY public.other"},
	} {
		if _, err := checkedRecoverySQL(card, tc.action, "", tc.inverse); !errors.Is(
			err, ErrRollbackMismatch) {
			t.Fatalf("accepted %d/%q: %v", tc.action, tc.inverse, err)
		}
	}
	sql, err := checkedRecoverySQL(card, id, "", drop)
	if err != nil || sql != drop {
		t.Fatalf("lost original approval: %q %v", sql, err)
	}
}
