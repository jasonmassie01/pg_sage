package upgradecheck

import (
	"errors"
	"testing"

	"github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/sre/changefeed"
)

// The previous producer committed open findings before storing the plan.
// Restore those exact otherwise orphaned rows from the same event, then boot
// two more times. Concurrent receipt locking is exercised in the producer tests.
func TestCutoverAdoptUnlinkedPreviousRows(t *testing.T) {
	d := postUpgradeFixture(t)
	d.exec(t, "DROP INDEX public.notes_a")
	ev := fakeEvents{events: []changefeed.Event{versionEventOf(d.upgradeEventID())}}
	down := errors.New("unavailable")
	_, err := newProducer(t, d, ev, failingPlans{err: down}, nil).Tick(d.ctx)
	if !errors.Is(err, down) || postUpgradePlans(t, d) != 0 {
		t.Fatalf("expected failed write and no plan, got %v", err)
	}
	d.exec(t, `UPDATE sage.findings SET status='open',
        recommended_sql='ANALYZE '||(detail->>'table')
        WHERE category='post_upgrade' AND status='pending_proposal'`)
	if openPostUpgradeFindings(t, d) != 2 {
		t.Fatal("missing previous producer's two unlinked findings")
	}
	for range 2 {
		r, err := newProducer(t, d, ev, nil, nil).Tick(d.ctx)
		if err != nil || len(r.Planned)+len(r.Existing) != 1 || postUpgradePlans(t, d) != 1 {
			t.Fatalf("expected a single resumable proposal, got %+v %v", r, err)
		}
		if n := countRows(t, d, `SELECT count(*) FROM sage.findings f
            JOIN sage.plan_step s ON s.finding_id=f.id WHERE f.status='open'
            AND f.category='post_upgrade' AND f.recommended_sql=s.proposed_sql`); n != 2 ||
			openPostUpgradeFindings(t, d) != 2 {
			t.Fatalf("linked findings %d, open %d", n, openPostUpgradeFindings(t, d))
		}
	}
}

func unacknowledgedPlan(t *testing.T, d liveDB) (*changeplan.Store, int64) {
	t.Helper()
	d.exec(t, "DROP INDEX public.notes_a",
		"CREATE TABLE public.manual WITH (autovacuum_enabled=false) AS SELECT 1 AS k")
	ev := fakeEvents{events: []changefeed.Event{versionEventOf(d.upgradeEventID())}}
	interrupted := errors.New("commit acknowledged late")
	plans := changeplan.NewStore(d.pool)
	store := interruptedProposal{plans, interrupted}
	if _, err := newProducer(t, d, ev, store, nil).Tick(d.ctx); !errors.Is(err, interrupted) ||
		postUpgradePlans(t, d) != 1 {
		t.Fatalf("expected one committed proposal, got %v", err)
	}
	var id int64
	if err := d.pool.QueryRow(d.ctx, "SELECT id FROM sage.plan").Scan(&id); err != nil || id <= 0 {
		t.Fatalf("expected a durable ID, got %d and %v", id, err)
	}
	return plans, id
}

func TestCutoverRejectedBeforeReceipt(t *testing.T) {
	d := postUpgradeFixture(t)
	store, id := unacknowledgedPlan(t, d)
	if err := store.Reject(d.ctx, id, "leave the imported statistics alone", 1); err != nil {
		t.Fatal(err)
	}
	requireInactiveReceipt(t, d)
	p, err := store.Get(d.ctx, id)
	if err != nil || p.Status != changeplan.StatusRejected || len(p.Steps) != 2 {
		t.Fatalf("owner decision was lost: %+v, %v", p, err)
	}
}

// Simulate restoring this database on a different major by changing only
// the pending event and plan identity. Do not claim a physical version change.
func TestCutoverSecondMoveBeforeReceipt(t *testing.T) {
	d := postUpgradeFixture(t)
	_, id := unacknowledgedPlan(t, d)
	const future = 200001
	const event = "version:major:140010->200001@2026-11-02T03:04:00Z"
	if _, err := d.pool.Exec(d.ctx, "UPDATE sage.plan SET origin_ref=$1 WHERE id=$2",
		originRef(d.name, future), id); err != nil {
		t.Fatal(err)
	}
	const move = `UPDATE sage.findings SET detail=detail || jsonb_build_object('change',$1::text),
        object_identifier=CASE WHEN category='post_upgrade_review'
            THEN 'manual upgrade review 200001' ELSE object_identifier END
        WHERE category IN ('post_upgrade','post_upgrade_review')`
	if _, err := d.pool.Exec(d.ctx, move, event); err != nil {
		t.Fatal(err)
	}
	requireInactiveReceipt(t, d)
}

func requireInactiveReceipt(t *testing.T, d liveDB) {
	t.Helper()
	for range 2 {
		out, err := newProducer(t, d, fakeEvents{}, nil, nil).Tick(d.ctx)
		if err != nil || len(out.Planned) != 0 || openPostUpgradeFindings(t, d) != 0 {
			t.Fatalf("reactivated SQL after the proposal no longer applied: %+v %v", out, err)
		}
		const pending = `SELECT count(*) FROM sage.findings WHERE
            (category='post_upgrade' AND status='pending_proposal') OR
            (category='post_upgrade_review' AND detail ? 'pending_review')`
		if countRows(t, d, pending) != 0 {
			t.Error("replay keeps retrying an ineligible receipt")
		}
		const manual = `SELECT count(*) FROM sage.findings WHERE category='post_upgrade_review'
            AND status='open' AND detail->>'planned_steps'='0'
            AND detail->>'work' LIKE '%public.manual%' AND recommended_sql=''`
		if countRows(t, d, manual) != 1 {
			t.Error("independent manual review lost or reported inactive plan work")
		}
	}
	requireAnalyzeCount(t, d, "public.notes", 0)
}

// A legacy write may outlive the change feed. The old plan could also
// have handed a step to the queue while the producer was unavailable.
func TestCutoverLegacyRowsOffFeed(t *testing.T) {
	d := postUpgradeFixture(t)
	ev := fakeEvents{events: []changefeed.Event{versionEventOf(d.upgradeEventID())}}
	down := errors.New("plan write failed")
	producer := newProducer(t, d, ev, failingPlans{err: down}, nil)
	if _, err := producer.Tick(d.ctx); !errors.Is(err, down) {
		t.Fatalf("missing interruption: %v", err)
	}
	d.exec(t, `UPDATE sage.findings SET status='open',recommended_sql=CASE
        WHEN object_type='table' THEN 'ANALYZE '||(detail->>'table')
        ELSE 'REINDEX INDEX CONCURRENTLY public.notes_a' END
        WHERE category='post_upgrade' AND status='pending_proposal'`,
		`INSERT INTO sage.action_queue(finding_id,proposed_sql,action_risk)
        SELECT id,recommended_sql,'low' FROM sage.findings WHERE category='post_upgrade'
        AND object_type='table' AND detail->>'table'='public.orders'`)
	if openPostUpgradeFindings(t, d) != 3 {
		t.Fatal("expected two legacy table suggestions and one collation suggestion")
	}
	for range 2 {
		r, err := newProducer(t, d, fakeEvents{}, nil, nil).Tick(d.ctx)
		if err != nil || len(r.Planned) != 0 || postUpgradePlans(t, d) != 0 {
			t.Fatalf("expired event produced work: %+v %v", r, err)
		}
		const old = `SELECT count(*) FROM sage.findings WHERE category='post_upgrade'
            AND status='resolved' AND resolved_at IS NOT NULL AND recommended_sql=''
            AND detail->>'resolved_reason'='proposal_not_stored'`
		const queued = `SELECT count(*) FROM sage.findings f JOIN sage.action_queue q
            ON q.finding_id=f.id WHERE f.category='post_upgrade' AND f.status='open'
            AND f.recommended_sql=q.proposed_sql AND q.status='pending'`
		if countRows(t, d, old) != 2 || countRows(t, d, queued) != 1 {
			t.Errorf("unlinked work persisted or queued work changed")
		}
	}
	requireAnalyzeCount(t, d, "public.notes", 0)
}
