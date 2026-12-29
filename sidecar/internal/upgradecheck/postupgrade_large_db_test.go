package upgradecheck

import (
	"fmt"
	"testing"

	"github.com/pg-sage/sidecar/internal/changeplan"
)

// Uses the real store and executor. The engine intentionally changes owners mid-phase.
// No concurrent writes to the isolated fixture other than the reviewed operator changes.
func TestPostUpgradeDB_LargeRefreshRestartsWithoutReplaying(t *testing.T) {
	var tables []string
	for n := 1; n <= 120; n++ {
		tables = append(tables, fmt.Sprintf("public.inventory_%d", n))
	}
	d := postUpgradeFixture(t, append(tables, "public.items")...)
	d.exec(t, `DO $body$ BEGIN
		FOR i IN 1..120 LOOP
			EXECUTE format('CREATE TABLE public.%I WITH (autovacuum_enabled=false)
                AS SELECT 1 AS id', 'inventory_' || i);
		END LOOP;
	END $body$`, "CREATE MATERIALIZED VIEW public.items AS SELECT 1 AS id")
	u := newUpgradeEngine(t, d)
	p := proposeUpgrade(t, d, u)
	if p.RefreshCount() != 123 || countRows(t, d, "SELECT count(*) FROM sage.plan_step_item") != 123 {
		t.Fatalf("refresh scope = %d", p.RefreshCount())
	}
	if _, err := u.store.Approve(d.ctx, p.ID, p.PlanHash, 7); err != nil {
		t.Fatal(err)
	}
	u.ticks(t, 1)
	requireAnalyzeCount(t, d, "public.notes", 1)
	d.exec(t, "DROP TABLE public.orders", "CREATE TABLE public.orders (different bool)")
	u = upgradeWorker(t, d, "phase-resume", nil)
	checkUpgradeLeaseHandoff(t, u, p.ID)
	for range 24 {
		u.ticks(t, 1)
		if u.plan(t, p.ID).Steps[2].Runtime.ActionLogID != nil {
			break
		}
	}
	got := u.plan(t, p.ID)
	if got.Steps[0].Runtime.State != changeplan.StateKept || got.Steps[0].Runtime.Attempt != 1 ||
		got.Steps[1].Runtime.State != changeplan.StateSkipped ||
		got.Steps[1].Runtime.ActionLogID != nil || got.Steps[1].Runtime.Attempt != 0 ||
		got.Steps[1].Runtime.StateReason != "This table was replaced." ||
		got.Steps[2].Runtime.ActionLogID == nil || got.Steps[2].Runtime.Attempt != 1 {
		t.Fatalf("skipped or repeated the wrong item: %+v", got.Steps[:3])
	}
	requireAnalyzeCount(t, d, "public.notes", 1)
	requireAnalyzeCount(t, d, "public.orders", 0)
	requireAnalyzeCount(t, d, "public.inventory_1", 1)
}

// A restart with another process identity may take over only after the
// previous lease expires. Advance just that timestamp in the isolated store.
func checkUpgradeLeaseHandoff(t *testing.T, u *upgradeEngine, planID int64) {
	t.Helper()
	u.ticks(t, 2)
	p := u.plan(t, planID)
	started := p.Steps[0].Runtime
	if started.State != changeplan.StateExecuted || started.ClaimedBy != "sidecar-1" ||
		started.ClaimedUntil == nil || started.ActionLogID == nil || started.Attempt != 1 ||
		p.Steps[1].Runtime.State != changeplan.StatePending ||
		p.Steps[2].Runtime.State != changeplan.StatePending {
		t.Fatalf("new process changed a live claim: %+v", p.Steps[:3])
	}
	tag, err := u.d.pool.Exec(u.d.ctx, `UPDATE sage.plan_step
 SET claimed_until=clock_timestamp()-interval '1 second'
 WHERE plan_id=$1 AND id=$2 AND claimed_by='sidecar-1' AND state='executed'
   AND claimed_until > clock_timestamp() AND action_log_id=$3`,
		planID, p.Steps[0].ID, *started.ActionLogID)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("expire original live claim: %s %v", tag, err)
	}
}
