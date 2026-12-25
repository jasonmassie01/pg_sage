package upgradecheck

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/changeplan"
)

func TestPostUpgradeDB_TwoWorkersCannotRepeatClaimedStatistics(t *testing.T) {
	d := postUpgradeFixture(t)
	ready, release := make(chan struct{}), make(chan struct{})
	once := sync.Once{}
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	first := upgradeWorker(t, d, "first", func() {
		once.Do(func() { close(ready); <-release })
	})
	second := upgradeWorker(t, d, "second", nil)
	p := proposeUpgrade(t, d, first)
	if _, err := first.store.Approve(d.ctx, p.ID, p.PlanHash, 7); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- first.engine.Tick(d.ctx) }()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("first worker stopped before the claim: %v", err)
	case <-time.After(20 * time.Second):
		t.Fatal("first worker never claimed the step")
	}
	second.ticks(t, 2)
	requireAnalyzeCount(t, d, "public.notes", 0)
	unblock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	before := filenode(t, d, "public.notes_a")
	first.awaitReindex(t, p.ID, before)
	first.assertStepTwoAfterStepOne(t, p.ID)
	first.judge(t, p.ID, "improved")
	first.ticks(t, 3)
	second.ticks(t, 2)
	requireAnalyzeCount(t, d, "public.notes", 1)
	requireAnalyzeCount(t, d, "public.orders", 1)
	assertUpgradeReceipts(t, d, first.plan(t, p.ID))
}

func assertUpgradeReceipts(t *testing.T, d liveDB, p changeplan.Plan) {
	t.Helper()
	n := countRows(t, d, `SELECT count(*) FROM sage.execution_attempt x
		JOIN sage.plan_step s ON s.finding_id=x.finding_id AND s.action_log_id=x.action_id
		JOIN sage.action_queue q ON q.id=s.queue_id AND q.action_log_id=x.action_id
		JOIN sage.action_log a ON a.id=x.action_id
		WHERE s.plan_id=$1 AND x.state='recorded' AND x.settled_at IS NOT NULL
		 AND a.sql_executed=s.proposed_sql AND x.operation=s.proposed_sql
		 AND x.pre_state #>> '{plan_proposal,plan_id}'=s.plan_id::text
		 AND x.pre_state #>> '{plan_proposal,step_id}'=s.id::text
		 AND x.pre_state #>> '{plan_proposal,plan_hash}'=$2
		 AND q.status='executed'`, p.ID, p.PlanHash)
	if n != 3 || p.Status != changeplan.StatusCompleted ||
		countRows(t, d, "SELECT count(*) FROM sage.execution_attempt") != 3 {
		t.Fatalf("wanted three unique durably linked approvals: %d %s", n, p.Status)
	}
}

func TestPostUpgradeBuild_KeepIndexMeasurementOnItsOwnWorkload(t *testing.T) {
	in := baseInput()
	in.Brief.QueryTime.Items = in.Brief.QueryTime.Items[1:]
	in.Fallback = nil
	d := buildPostUpgrade(in)
	if len(d.Plan.Steps) != 1 || d.Plan.Steps[0].ProposedSQL != "ANALYZE public.orders" ||
		!strings.Contains(strings.Join(d.Operator, " "), "no target queries") {
		t.Fatalf("must not judge an unrelated index using orders queries: %+v", d)
	}
	in.Fallback = []int64{304}
	d = buildPostUpgrade(in)
	last := d.Plan.Steps[len(d.Plan.Steps)-1]
	if last.ActionType != ReindexAction || len(last.TargetQueryIDs) != 1 ||
		last.TargetQueryIDs[0] != 304 {
		t.Fatalf("fallback must exclude unrelated statistics queries: %+v", last)
	}
}

func TestPostUpgradeBuild_PG18NeedsTransferEvidence(t *testing.T) {
	in := baseInput()
	in.Change = VersionChange{Old: 170002, New: 180002}
	for _, method := range []string{PGUpgrade, Logical, BlueGreen, ""} {
		in.Brief.Method = method
		d := buildPostUpgrade(in)
		msg := strings.Join(d.Skipped, " ")
		if !strings.Contains(msg, "Confirm") || !strings.Contains(msg, "--no-statistics") ||
			!strings.Contains(msg, "extended statistics") || !strings.Contains(msg, "ANALYZE") {
			t.Fatalf("%s cannot assume statistics survived the upgrade: %q", method, msg)
		}
	}
}
