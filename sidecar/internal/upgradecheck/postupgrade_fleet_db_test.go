package upgradecheck

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/sre/changefeed"
)

func registeredWorker(t *testing.T, d liveDB, id *int) *upgradeEngine {
	t.Helper()
	u := newUpgradeEngine(t, d)
	if err := u.manual.EnableStandingPolicy(d.ctx, "unattended", id); err != nil {
		t.Fatal(err)
	}
	doc := policy.UnattendedProfile()
	doc.MaintenanceWindows = []string{"always"}
	u.manual.EnableStandingPolicyDocument(doc, nil)
	return u
}

func scopedUpgrade(t *testing.T, d liveDB, u *upgradeEngine, id *int) changeplan.Plan {
	t.Helper()
	ev := fakeEvents{events: []changefeed.Event{versionEventOf(d.upgradeEventID())}}
	producer := newProducer(t, d, ev, nil, nil)
	producer.opts.DatabaseID = id
	out, err := producer.Tick(d.ctx)
	if err != nil || len(out.Planned) != 1 {
		t.Fatalf("proposed %+v %v", out, err)
	}
	p := u.plan(t, out.Planned[0])
	if (p.DatabaseID == nil) != (id == nil) || (id != nil && *id != *p.DatabaseID) {
		t.Fatalf("plan missing its database registration %v", id)
	}
	if _, err = u.store.Approve(d.ctx, p.ID, p.PlanHash, 7); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPostUpgradeDB_RegisteredDatabaseKeepsItsReceiptsAcrossRestarts(t *testing.T) {
	d := postUpgradeFixture(t)
	id := 37
	u := registeredWorker(t, d, &id)
	p := scopedUpgrade(t, d, u, &id)
	before := filenode(t, d, "public.notes_a")
	u.ticks(t, 1)
	u = registeredWorker(t, d, &id)
	u.awaitReindex(t, p.ID, before)
	u.judge(t, p.ID, "improved")
	u.ticks(t, 4)
	assertUpgradeReceipts(t, d, u.plan(t, p.ID))
	if n := countRows(t, d, `SELECT count(*) FROM sage.action_log a
        JOIN sage.action_queue q ON q.action_log_id=a.id AND q.database_id=a.database_id
        JOIN sage.plan_step s ON s.queue_id=q.id AND s.action_log_id=a.id
        JOIN sage.plan p ON p.id=s.plan_id AND p.database_id=a.database_id
        WHERE p.id=$1 AND a.database_id=$2`, p.ID, id); n != 3 {
		t.Fatalf("only %d of 3 operations trace back to the registered database", n)
	}
}

func TestPostUpgradeDB_StaleRegistrationStopsBeforeDispatch(t *testing.T) {
	same, other := 37, 38
	for _, tc := range []struct {
		name         string
		plan, worker *int
	}{
		{"new enrollment", nil, &other},
		{"different enrollment", &same, &other},
		{"detached", &same, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := postUpgradeFixture(t)
			u := registeredWorker(t, d, tc.worker)
			p := scopedUpgrade(t, d, u, tc.plan)
			u.ticks(t, 5)
			got := u.plan(t, p.ID)
			if got.Status != changeplan.StatusHalted ||
				got.Steps[0].Runtime.ActionLogID != nil ||
				countRows(t, d, "SELECT count(*) FROM sage.execution_attempt") != 0 {
				t.Fatalf("registration mismatch dispatched: %s %+v", got.Status, got.Steps[0].Runtime)
			}
			requireAnalyzeCount(t, d, "public.notes", 0)
			requireAnalyzeCount(t, d, "public.orders", 0)
		})
	}
}
