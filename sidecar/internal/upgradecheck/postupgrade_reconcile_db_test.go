package upgradecheck

import (
	"fmt"
	"testing"

	"github.com/pg-sage/sidecar/internal/changeplan"
)

// 2.7.1 first persisted a manual item with a positive planned count before
// attempting to write any step or proposal. Model a crash at that boundary.
func TestCutoverHistoricalCountWithoutPlan(t *testing.T) {
	d := postUpgradeFixture(t)
	const orphan = `INSERT INTO sage.findings(category,severity,object_type,
        object_identifier,title,detail,recommendation,recommended_sql,rollback_sql,status)
        VALUES ('post_upgrade_review','warning','database',$1,'Manual checks',
            jsonb_build_object('change',$2::text,'database',$3::text,'operator_only',true,
            'planned_steps',2,'work',jsonb_build_array('Check public.manual',$4::text)),
            $4,'','','open')`
	const old = "REINDEX INDEX CONCURRENTLY public.overflow: past the plan's " +
		"50 steps; run it after the plan"
	ident := fmt.Sprintf("manual upgrade review %d", d.major*10000+2)
	tag, err := d.pool.Exec(d.ctx, orphan, ident, d.upgradeEventID(), d.name, old)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("seed original handoff: %v %v", tag, err)
	}
	requireInactiveReceipt(t, d)
	const truthful = `SELECT count(*) FROM sage.findings
        WHERE category='post_upgrade_review' AND status='open'
        AND detail->>'work' LIKE '%public.overflow%'
        AND detail->>'work' NOT LIKE '%after the plan%'
        AND recommendation NOT LIKE '%after the plan%' AND NOT (detail ? 'proposal_id')`
	if countRows(t, d, truthful) != 1 || postUpgradePlans(t, d) != 0 {
		t.Errorf("legacy handoff asked the operator to follow a missing proposal")
	}
}

func TestCutoverDecisionAfterReceipt(t *testing.T) {
	for _, choice := range []string{"reject", "cancel"} {
		t.Run(choice, func(t *testing.T) {
			d := postUpgradeFixture(t)
			store, id := unacknowledgedPlan(t, d)
			r, err := newProducer(t, d, fakeEvents{}, nil, nil).Tick(d.ctx)
			if err != nil || len(r.Existing) != 1 || openPostUpgradeFindings(t, d) != 2 {
				t.Fatalf("missing initial advice: %+v, %v", r, err)
			}
			status := changeplan.StatusRejected
			if choice == "cancel" {
				p, err := store.Get(d.ctx, id)
				if err != nil || len(p.Steps) != 2 {
					t.Fatalf("missing proposed steps: %+v %v", p, err)
				}
				if _, err := store.Approve(d.ctx, id, p.PlanHash, 7); err != nil {
					t.Fatal(err)
				}
				status = changeplan.StatusCancelled
				err = store.Cancel(d.ctx, id, "wait for a maintenance window", 7)
				if err != nil {
					t.Fatal(err)
				}
			} else if err := store.Reject(d.ctx, id, "do not refresh", 7); err != nil {
				t.Fatal(err)
			}
			requireInactiveReceipt(t, d)
			p, err := store.Get(d.ctx, id)
			if err != nil || p.Status != status || len(p.Steps) != 2 {
				t.Fatalf("lost the decision or its steps: %+v %v", p, err)
			}
		})
	}
}

func TestCutoverReplacementBeforeReceipt(t *testing.T) {
	d := postUpgradeFixture(t)
	_, id := unacknowledgedPlan(t, d)
	d.exec(t, "DROP TABLE public.orders",
		"CREATE TABLE public.orders WITH (autovacuum_enabled=false) AS SELECT 77 AS id")
	requireInactiveReceipt(t, d)
	const rows = "SELECT count(*) FROM public.orders WHERE id=77"
	const history = "SELECT count(*) FROM sage.plan_step WHERE plan_id=$1"
	if countRows(t, d, rows) != 1 || countRows(t, d, history, id) != 2 {
		t.Error("reconciliation changed the replacement or removed the stored proposal")
	}
	requireAnalyzeCount(t, d, "public.orders", 0)
}
