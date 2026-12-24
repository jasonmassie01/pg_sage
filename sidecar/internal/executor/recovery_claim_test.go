package executor

import (
	"context"
	"testing"
	"time"
)

// The source row can settle after a user loads the card or after approval.
// Change that row before the claim, reproducing the interleaving without
// timing-dependent sleeps. The original claim must be refused atomically.
func TestReviewRecoveryClaimHonorsChangedEvidence(t *testing.T) {
	f := newRestoreFixture(t, false)
	if err := SetEmergencyStop(f.ctx, f.pool, true, "fixture"); err != nil {
		t.Fatal(err)
	}
	f.monitor()
	card := f.restoreCard(t)
	if err := SetEmergencyStop(f.ctx, f.pool, false, "fixture"); err != nil {
		t.Fatal(err)
	}
	set := func(inverse, outcome string) {
		t.Helper()
		tag, err := f.pool.Exec(f.ctx, `UPDATE sage.action_log SET rollback_sql=$2,outcome=$3
 WHERE id=$1`, f.action, inverse, outcome)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("fixture row changed %v: %v", tag, err)
		}
	}
	set(card.ProposedSQL+" WHERE a IS NULL", "rollback_withheld")
	if r := f.e.ApprovalReadiness(card, time.Now()); r.Eligible || r.DeferReason == "" {
		t.Fatalf("changed predicate still actionable: %+v", r)
	}
	set(card.ProposedSQL, "rollback_withheld")
	approved := approveEffectCard(t, f.e, card, 1)
	ctx := context.WithValue(f.ctx, approvedProposalKey{}, approved)
	set(card.ProposedSQL+" WHERE a > 1", "rollback_withheld")
	if f.e.claimRollback(ctx, f.action) {
		t.Fatal("claimed an unapproved operation")
	}
	set(card.ProposedSQL, "already_restored")
	if f.e.claimRollback(ctx, f.action) {
		t.Fatal("claimed an already restored action")
	}
	if outcome, _ := f.outcome(t); outcome != "already_restored" {
		t.Fatalf("overwrote terminal outcome: %s", outcome)
	}
}
