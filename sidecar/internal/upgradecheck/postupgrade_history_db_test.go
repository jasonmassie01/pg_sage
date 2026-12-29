package upgradecheck

import (
	"errors"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/sre/changefeed"
)

// Interleave the owner and producer at the committed proposal boundary.
// TestPostUpgradeDB_TwoChangeEventsAndEightProducersMakeOnePlan drives concurrent workers.
func TestCutoverWithdrawStaleProposal(t *testing.T) {
	d := postUpgradeFixture(t)
	store, id := unacknowledgedPlan(t, d)
	before, err := store.Get(d.ctx, id)
	if err != nil || before.Status != changeplan.StatusProposed {
		t.Fatalf("missing original proposal: %v %v", before.Status, err)
	}
	d.exec(t, "ALTER TABLE public.orders RENAME TO former_orders",
		"CREATE TABLE public.orders AS SELECT 77 AS id")
	requireInactiveReceipt(t, d)
	after, err := store.Get(d.ctx, id)
	if err != nil || after.Status != changeplan.StatusVoided || before.PlanHash != after.PlanHash ||
		len(after.Steps) != len(before.Steps) {
		t.Fatalf("obsolete proposal still current or rewritten: %v, %v", after.Status, err)
	}
	history, err := store.Events(d.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	voided := 0
	for _, event := range history {
		if event.Kind == changeplan.EventVoided {
			voided++
			if event.Actor != postUpgradeCreator || event.Detail["reason"] != "upgrade_target_changed" {
				t.Fatalf("missing producer or reason for withdrawal: %+v", event)
			}
		}
	}
	if voided != 1 || countRows(t, d, "SELECT count(*) FROM public.orders WHERE id=77") != 1 {
		t.Fatalf("require exactly one withdrawal and the untouched replacement, got %d", voided)
	}
}

func TestCutoverApprovedBeforeAcknowledgement(t *testing.T) {
	d := postUpgradeFixture(t)
	store, id := unacknowledgedPlan(t, d)
	plan, err := store.Get(d.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Approve(d.ctx, id, plan.PlanHash, 7); err != nil {
		t.Fatal(err)
	}
	emptyFeed(t, d)
	plan, err = store.Get(d.ctx, id)
	if err != nil || plan.Status != changeplan.StatusApproved {
		t.Fatalf("lost the owner's decision: %v, %v", plan.Status, err)
	}
	const settled = `SELECT count(*) FROM sage.findings WHERE category='post_upgrade_review'
		AND status='open' AND NOT (detail ? 'pending_review')
		AND detail->>'work' LIKE '%public.manual%' AND (detail->>'proposal_id')::bigint=$1
		AND detail->>'planned_steps'='2'`
	if countRows(t, d, settled, id) != 1 {
		t.Error("open manual review does not reflect the committed, approved proposal")
	}
	const pending = `SELECT count(*) FROM sage.findings WHERE status='pending_proposal'`
	if countRows(t, d, pending) != 0 {
		t.Error("an approved proposal is still waiting on its initial receipt")
	}
	requireAnalyzeCount(t, d, "public.orders", 0)
}

func emptyFeed(t *testing.T, d liveDB) {
	t.Helper()
	for range 2 {
		r, err := newProducer(t, d, fakeEvents{}, nil, nil).Tick(d.ctx)
		if err != nil || len(r.Planned) != 0 {
			t.Fatalf("unexpected new plan or failed recovery: %+v %v", r, err)
		}
	}
}

func TestCutoverRetainSuppressedChoice(t *testing.T) {
	d := postUpgradeFixture(t)
	ev := interruptedRefresh(t, d)
	d.exec(t, `UPDATE sage.findings SET status='suppressed',suppressed_until=now()+interval '1 day',
		recommended_sql='ANALYZE public.orders' WHERE category='post_upgrade'
		AND detail->>'table'='public.orders'`)
	for range 2 {
		if _, err := newProducer(t, d, ev, nil, nil).Tick(d.ctx); err != nil {
			t.Fatal(err)
		}
		const one = `SELECT count(*) FROM sage.findings WHERE category='post_upgrade'
			AND detail->>'table'='public.orders' AND status='suppressed'
			AND suppressed_until>now()`
		const blocked = `SELECT count(*) FROM sage.plan_step
			WHERE proposed_sql='ANALYZE public.orders'`
		if countRows(t, d, one) != 1 || countRows(t, d, blocked) != 0 {
			t.Error("an earlier decision was lost or the same table was proposed again")
		}
	}
}

func interruptedRefresh(t *testing.T, d liveDB) fakeEvents {
	t.Helper()
	d.exec(t, "DROP INDEX public.notes_a")
	ev := fakeEvents{events: []changefeed.Event{versionEventOf(d.upgradeEventID())}}
	fault := errors.New("interruption before plan storage")
	_, err := newProducer(t, d, ev, failingPlans{err: fault}, nil).Tick(d.ctx)
	if !errors.Is(err, fault) || postUpgradePlans(t, d) != 0 {
		t.Fatalf("expected failure before proposal: %v", err)
	}
	return ev
}

func TestCutoverLastUnstoredDraft(t *testing.T) {
	d := postUpgradeFixture(t)
	interruptedRefresh(t, d)
	// Simulate an installation with no unrelated manual checks. Keep only
	// the last draft. This covers the oldest producer without a handoff.
	d.exec(t, `DELETE FROM sage.findings WHERE category='post_upgrade_review' OR
		(category='post_upgrade' AND detail->>'table'<>'public.orders')`)
	const only = `SELECT count(*) FROM sage.findings WHERE category='post_upgrade'
		AND status='pending_proposal' AND detail->>'table'='public.orders'`
	if countRows(t, d, only) != 1 {
		t.Fatal("missing the only pending draft")
	}
	emptyFeed(t, d)
	const next = `SELECT count(*) FROM sage.findings WHERE category='post_upgrade_review'
		AND status='open' AND recommended_sql='' AND detail->>'operator_only'='true'
		AND detail->>'planned_steps'='0' AND recommendation LIKE '%public.orders%'`
	if countRows(t, d, next) != 1 || countRows(t, d, only) != 0 {
		t.Error("lost the operator follow-up for the last interrupted step")
	}
	requireAnalyzeCount(t, d, "public.orders", 0)
}

func TestCutoverManualWorkAcrossTwoFailures(t *testing.T) {
	d := postUpgradeFixture(t)
	ch, ok := VersionChangeOf(versionEventOf(d.upgradeEventID()))
	if !ok {
		t.Fatal("invalid upgrade fixture")
	}
	in := postUpgradeInput{Change: ch, Database: d.name}
	conn, err := d.pool.Acquire(d.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	first := postUpgradeDraft{Operator: []string{"Review public.orders."}}
	next := postUpgradeDraft{Operator: []string{"Review public.notes."}}
	next.Plan.Steps = make([]changeplan.Step, 1)
	last := postUpgradeDraft{}
	last.Plan.Steps = make([]changeplan.Step, 2)
	for _, attempt := range []postUpgradeDraft{first, next, last} {
		if err := recordUpgradeReview(d.ctx, conn, in, attempt); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := settleUpgradeReview(d.ctx, conn, d.name, ch, 0); err != nil {
			t.Fatal(err)
		}
		var advice string
		const check = `SELECT recommendation FROM sage.findings
			WHERE category='post_upgrade_review' AND status='open'
			  AND detail->>'planned_steps'='0' AND NOT (detail ? 'pending_review')`
		err := conn.QueryRow(d.ctx, check).Scan(&advice)
		if err != nil || strings.Count(advice, "public.notes") != 1 ||
			strings.Count(advice, "public.orders") != 1 {
			t.Errorf("lost or duplicated manual advice: %q, %v", advice, err)
		}
	}
}
