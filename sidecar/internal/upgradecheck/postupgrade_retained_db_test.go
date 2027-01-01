package upgradecheck

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/changeplan"
)

// Keep an explicit next step for every untouched object. Neither one of these
// tables has had the work carried out when the proposal reaches its terminal state.
func TestCutoverStaleBatchRetainsAllChecks(t *testing.T) {
	d := postUpgradeFixture(t)
	unacknowledgedPlan(t, d)
	d.exec(t, "ALTER TABLE public.orders RENAME TO deliveries")
	requireInactiveReceipt(t, d)
	const check = `SELECT count(*) FROM sage.findings WHERE category='post_upgrade_review'
        AND status='open' AND recommended_sql='' AND detail->>'operator_only'='true'
        AND detail->>'work' LIKE '%public.orders%'
        AND detail->>'work' LIKE '%public.notes%' AND detail->>'work' LIKE '%public.manual%'`
	if countRows(t, d, check) != 1 {
		t.Error("no handoff for every unchecked object after the proposal ended")
	}
}

// With no positive evidence of a target change, withdraw the stale advice,
// but never assume that a missing receipt means the operator's plan changed.
func TestCutoverIncompleteReceipt(t *testing.T) {
	d := postUpgradeFixture(t)
	store, id := unacknowledgedPlan(t, d)
	d.exec(t, `UPDATE sage.findings SET detail=detail-'analyze_node'
        WHERE category='post_upgrade' AND detail->>'table'='public.orders'`)
	requireInactiveReceipt(t, d)
	p, err := store.Get(d.ctx, id)
	if err != nil || p.Status != changeplan.StatusProposed || len(p.Steps) != 2 {
		t.Fatalf("incomplete metadata should not cancel the plan: %+v %v", p, err)
	}
}

// A saved edit transfers responsibility to the operator. The receipt pass
// cannot make that decision for them, even when another step becomes stale.
func TestCutoverRetainEditedProposal(t *testing.T) {
	d := postUpgradeFixture(t)
	store, id := unacknowledgedPlan(t, d)
	p, err := store.Get(d.ctx, id)
	if err != nil || len(p.Steps) != 2 {
		t.Fatalf("expected two steps: %+v %v", p, err)
	}
	first := p.Steps[0]
	first.DeadlineMinutes++
	edited, err := store.UpdateStep(d.ctx, id, first, changeplan.NewDBResolver(d.pool, d.pool))
	if err != nil || p.PlanHash == edited.PlanHash {
		t.Fatalf("expected a real edit: %+v %v", edited, err)
	}
	d.exec(t, "DROP TABLE public.orders")
	requireInactiveReceipt(t, d)
	p, err = store.Get(d.ctx, id)
	if err != nil || p.Status != changeplan.StatusProposed || p.PlanHash != edited.PlanHash {
		t.Fatalf("lost the operator's edit: %+v %v", p, err)
	}
}
