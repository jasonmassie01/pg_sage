package executor

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Distinguish a real unused window from a newly reset server without a
// week-long fixture. Only the evidence clock moves.
func TestIndexDropUnused_RecoveryAndLateEvidence(t *testing.T) {
	f := newIndexDropFixture(t, "CREATE INDEX idx_b ON public.orders (status)")
	id := f.finding(t, "unused_index", "idx_b", observedIDs(t, f))
	before := indexDef(t, t.Context(), f.pool, "idx_b")
	late := false
	f.e.unusedNow = func() time.Time {
		if late {
			return time.Now()
		}
		return time.Now().Add(8 * 24 * time.Hour)
	}
	f.e.indexDropHooks.beforeCheck = func(context.Context) error {
		late = true
		return nil
	}
	if _, err := f.approve(t, id, "idx_b"); !errors.Is(err, ErrUnusedEvidenceBroken) ||
		!f.has(t, "idx_b") {
		t.Fatalf("late break = %v, expected the real recent epoch to retain the index", err)
	}
	f.reset(t, "CREATE INDEX idx_b ON public.orders (status)")
	late = false
	f.e.indexDropHooks.beforeCheck = nil
	id = f.finding(t, "unused_index", "idx_b", observedIDs(t, f))
	action, err := f.approve(t, id, "idx_b")
	if err != nil || action <= 0 || f.has(t, "idx_b") {
		t.Fatalf("drop = %d %v", action, err)
	}
	if err := f.e.RollbackAction(t.Context(), action, "undo"); err != nil {
		t.Fatalf("undo = %v", err)
	}
	if got := indexDef(t, t.Context(), f.pool, "idx_b"); got != before {
		t.Fatalf("restored %q, want %q", got, before)
	}
}

func TestIndexDropCheck_CustodianCapturesKeptCopy(t *testing.T) {
	f := newIndexDropFixture(t, "CREATE INDEX idx_a ON public.orders (status)",
		"CREATE INDEX idx_b ON public.orders (status)")
	sql := dropStatement("idx_b")
	proposal := CustodianProposal{Feature: "duplicate_index", SQL: sql,
		Evidence: detailMap([]byte(dropA))}
	r := custodianRun{executor: f.e, proposal: proposal, finding: custodianFinding(proposal)}
	state := map[string]any{}
	ctx, err := r.prepareCustodianDrop(t.Context(), state)
	if err != nil || indexDropFrom(ctx) == nil || state["kept_index"] != "public.idx_a" ||
		r.finding.RollbackSQL != indexDef(t, t.Context(), f.pool, "idx_b")+";" {
		t.Fatalf("drop = %v, state = %v, restore = %q", err, state, r.finding.RollbackSQL)
	}
	mustExec(t, f.pool, t.Context(), "DROP INDEX public.idx_a")
	err = f.e.executeCustodianSQL(ctx, sql, ActionPolicyDecision{}, state)
	assertDropRefused(t, f, err, "idx_b", "it is gone")
}
