package upgradecheck

import (
	"errors"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/sre/changefeed"
)

// The producer serializes by destination. These schedules place an intervening
// committed edit, manual closure or suppression after the initial publication.
func settledProposal(t *testing.T, d liveDB) (*changeplan.Store, int64) {
	t.Helper()
	store, id := unacknowledgedPlan(t, d)
	emptyFeed(t, d)
	if openPostUpgradeFindings(t, d) != 2 {
		t.Fatal("expected a settled two-table proposal")
	}
	return store, id
}

func requireNotesCheck(t *testing.T, d liveDB) {
	t.Helper()
	const query = `SELECT count(*) FROM sage.findings WHERE category='post_upgrade_review'
        AND status='open' AND recommended_sql='' AND detail->>'operator_only'='true'
        AND detail->>'work' LIKE '%public.notes%' AND detail->>'planned_steps'='0'`
	if countRows(t, d, query) != 1 {
		t.Error("lost the next step for the untouched public.notes")
	}
	requireAnalyzeCount(t, d, "public.notes", 0)
}

func TestCutoverHiddenCitation(t *testing.T) {
	d := postUpgradeFixture(t)
	store, id := settledProposal(t, d)
	d.exec(t, `UPDATE sage.findings SET status='suppressed',suppressed_until=now()+interval '1 day'
        WHERE category='post_upgrade' AND detail->>'table'='public.orders'`,
		"DROP TABLE public.orders")
	emptyFeed(t, d)
	p, err := store.Get(d.ctx, id)
	if err != nil || p.Status != changeplan.StatusVoided {
		t.Errorf("suppression hid the stale proposal: %v %v", p.Status, err)
	}
	const kept = `SELECT count(*) FROM sage.findings WHERE status='suppressed'
        AND detail->>'table'='public.orders' AND suppressed_until>now()`
	if countRows(t, d, kept) != 1 {
		t.Error("lost the suppression")
	}
	requireNotesCheck(t, d)
}

func TestCutoverKeepDecisionAndHold(t *testing.T) {
	d := postUpgradeFixture(t)
	store, id := settledProposal(t, d)
	p, err := store.Get(d.ctx, id)
	if err != nil || len(p.Steps) != 2 {
		t.Fatalf("load plan: %v", err)
	}
	first := p.Steps[0]
	first.DeadlineMinutes++
	edited, err := store.UpdateStep(d.ctx, id, first, changeplan.NewDBResolver(d.pool, d.pool))
	if err != nil || p.PlanHash == edited.PlanHash {
		t.Fatalf("edit: %v", err)
	}
	d.exec(t, "ALTER TABLE public.orders RENAME TO old_orders")
	emptyFeed(t, d)
	p, err = store.Get(d.ctx, id)
	if err != nil || p.Status != changeplan.StatusProposed || p.PlanHash != edited.PlanHash ||
		!strings.Contains(p.PauseReason, "Check the upgraded database") {
		t.Errorf("expected a held edit: status=%v reason=%q err=%v", p.Status, p.PauseReason, err)
	}
	requireNotesCheck(t, d)
	_, err = store.ApproveStep(d.ctx, id, first.ID, p.PlanHash, 7, changeplan.ViaAPI)
	if !errors.Is(err, changeplan.ErrNotApprovable) {
		t.Errorf("stale step should require a new proposal, got %v", err)
	}
	if _, err = store.Approve(d.ctx, id, p.PlanHash, 7); !errors.Is(err, changeplan.ErrNotApprovable) {
		t.Errorf("stale plan should require a new proposal, got %v", err)
	}
	if err := store.Reject(d.ctx, id, "regenerate from current objects", 7); err != nil {
		t.Errorf("could not dismiss the obsolete proposal: %v", err)
	}
}

func TestCutoverMachineSuperseded(t *testing.T) {
	d := postUpgradeFixture(t)
	settledProposal(t, d)
	// Recreate a first handoff retired automatically when every check fit
	// in the plan. PG18+ also has a transfer review in the normal fixture.
	d.exec(t, `UPDATE sage.findings SET status='resolved',resolved_at=now(),
        detail=detail || '{"resolved_reason":"superseded_by_proposal"}'::jsonb
        WHERE category='post_upgrade_review'`, "DROP TABLE public.orders")
	emptyFeed(t, d)
	requireNotesCheck(t, d)
	const history = `SELECT count(*) FROM sage.findings WHERE category='post_upgrade_review'
        AND status='resolved' AND detail->>'resolved_reason'='superseded_by_proposal'`
	if countRows(t, d, history) != 1 {
		t.Error("lost the closed review")
	}
}

func TestCutoverUnstoredSibling(t *testing.T) {
	d := postUpgradeFixture(t)
	interruptedRefresh(t, d)
	d.exec(t, `UPDATE sage.findings SET
        recommended_sql='ANALYZE '||(detail->>'table'),
        status=CASE WHEN detail->>'table'='public.orders' THEN 'suppressed' ELSE 'open' END
        WHERE category='post_upgrade'`)
	ev := fakeEvents{events: []changefeed.Event{versionEventOf(d.upgradeEventID())}}
	for range 2 {
		_, err := newProducer(t, d, ev, nil, nil).Tick(d.ctx)
		if err != nil || postUpgradePlans(t, d) != 0 {
			t.Fatalf("expected manual follow-up: %v", err)
		}
		requireNotesCheck(t, d)
	}
}
