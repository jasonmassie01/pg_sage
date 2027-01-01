package upgradecheck

import (
	"context"
	"errors"
	"testing"

	"github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/sre/changefeed"
)

// Interrupt after the real plan commits but before the producer can mark the
// corresponding review. The next producer has only the stored evidence.
type interruptedProposal struct {
	PlanCreator
	failure error
}

func (s interruptedProposal) Create(ctx context.Context, p changeplan.Plan,
	r changeplan.Resolver) (changeplan.Plan, error) {
	got, err := s.PlanCreator.Create(ctx, p, r)
	if err != nil {
		return got, err
	}
	return changeplan.Plan{}, s.failure
}

// Two proposed tables and an independent manual table. Only a successful
// proposal can retire the original size exclusions. Existing producer tests
// exercise races for this same event and its session advisory lock.
func TestPostUpgradeDB_MixedReviewWaitsForDurableProposal(t *testing.T) {
	d := postUpgradeFixture(t)
	d.exec(t, "DROP INDEX public.notes_a",
		"CREATE TABLE public.untracked WITH (autovacuum_enabled=false) AS SELECT 1 AS k")
	ev := fakeEvents{events: []changefeed.Event{versionEventOf(d.upgradeEventID())}}
	limited := newProducer(t, d, ev, nil, nil)
	limited.opts.MaxTableBytes = 1
	out, err := limited.Tick(d.ctx)
	if err != nil || len(out.Planned) != 0 || postUpgradePlans(t, d) != 0 {
		t.Fatalf("size exclusions: %+v %v", out, err)
	}
	requireUnplannedReview(t, d)
	down := errors.New("plan store offline")
	_, err = newProducer(t, d, ev, failingPlans{err: down}, nil).Tick(d.ctx)
	if !errors.Is(err, down) || postUpgradePlans(t, d) != 0 {
		t.Fatalf("expected a failed write and no plan: %v", err)
	}
	requireUnplannedReview(t, d)
	crash := errors.New("interrupted after commit")
	store := interruptedProposal{changeplan.NewStore(d.pool), crash}
	_, err = newProducer(t, d, ev, store, nil).Tick(d.ctx)
	if !errors.Is(err, crash) || postUpgradePlans(t, d) != 1 {
		t.Fatalf("expected one durable proposal before interruption: %v", err)
	}
	for range 2 {
		retry, err := newProducer(t, d, ev, nil, nil).Tick(d.ctx)
		if err != nil || len(retry.Existing) != 1 || len(retry.Planned) != 0 ||
			postUpgradePlans(t, d) != 1 || openPostUpgradeFindings(t, d) != 2 {
			t.Fatalf("unexpected replay: %+v %v", retry, err)
		}
		requireRemainingReview(t, d)
	}
	requireAnalyzeCount(t, d, "public.notes", 0)
	requireAnalyzeCount(t, d, "public.orders", 0)
}

const mixedReview = `SELECT count(*) FROM sage.findings f WHERE category='post_upgrade_review'
 AND status='open' AND occurrence_count=1 AND action_log_id IS NULL AND recommended_sql=''
 AND detail->>'change'=$1 AND detail->>'operator_only'='true'
 AND detail->>'work' LIKE '%public.untracked%'
 AND NOT EXISTS (SELECT FROM sage.plan_step s WHERE s.finding_id=f.id)`

func requireUnplannedReview(t *testing.T, d liveDB) {
	t.Helper()
	n := countRows(t, d, mixedReview+` AND detail->>'planned_steps'='0'
        AND detail->>'work' LIKE '%public.notes%' AND detail->>'work' LIKE '%public.orders%'
        AND recommendation LIKE '%analyze_max_table_mb%'`, d.upgradeEventID())
	if n != 1 {
		t.Errorf("without a durable proposal the original exclusions must remain visible, got %d", n)
	}
}

func requireRemainingReview(t *testing.T, d liveDB) {
	t.Helper()
	n := countRows(t, d, mixedReview+` AND detail->>'planned_steps'='2'
        AND detail->>'work' NOT LIKE '%public.notes%' AND detail->>'work' NOT LIKE '%public.orders%'
        AND detail->>'work' NOT LIKE '%analyze_max_table_mb%'
        AND detail->>'work' LIKE '%no target queries%'
        AND recommendation LIKE '%public.untracked%'`, d.upgradeEventID())
	if n != 1 {
		t.Fatalf("expected only the remaining work after replay, got %d", n)
	}
}

// Start with no saved guidance. Proposed work is not durable while the store
// is down. A different owner limit on retry must replace the pending scope.
// TestPostUpgradeDB_TwoChangeEventsAndEightProducersMakeOnePlan exercises the
// shared producer lock. This test controls the sequence of failures instead.
func TestPostUpgradeDB_MixedReviewFirstWriteAndChangedScope(t *testing.T) {
	d := postUpgradeFixture(t)
	d.exec(t, "DROP INDEX public.notes_a",
		"CREATE TABLE public.untracked WITH (autovacuum_enabled=false) AS SELECT 1 AS k")
	ev := fakeEvents{events: []changefeed.Event{versionEventOf(d.upgradeEventID())}}
	down := errors.New("store unavailable")
	out, err := newProducer(t, d, ev, failingPlans{err: down}, nil).Tick(d.ctx)
	if !errors.Is(err, down) || len(out.Planned) != 0 || postUpgradePlans(t, d) != 0 {
		t.Fatalf("failed store recorded a proposal: %+v %v", out, err)
	}
	if countRows(t, d, mixedReview+` AND detail->>'planned_steps'='0'
        AND NOT (detail ? 'proposal_id')
        AND detail->>'work' LIKE '%no target queries%'`, d.upgradeEventID()) != 1 {
		t.Fatal("manual work missing or an uncommitted proposal presented as stored")
	}
	limited := newProducer(t, d, ev, nil, nil)
	limited.opts.MaxTableBytes = 1
	out, err = limited.Tick(d.ctx)
	if err != nil || len(out.Planned) != 0 || postUpgradePlans(t, d) != 0 {
		t.Fatalf("size exclusions: %+v %v", out, err)
	}
	requireUnplannedReview(t, d)
	out, err = newProducer(t, d, ev, nil, nil).Tick(d.ctx)
	if err != nil || len(out.Planned) != 1 || postUpgradePlans(t, d) != 1 {
		t.Fatalf("want one proposal %+v %v", out, err)
	}
	requireRemainingReview(t, d)
	if countRows(t, d, mixedReview+` AND (detail->>'proposal_id')::bigint=$2
        AND NOT (detail ? 'awaiting_proposal')`, d.upgradeEventID(), out.Planned[0]) != 1 {
		t.Fatal("remaining work has no receipt for the actual plan")
	}
}
