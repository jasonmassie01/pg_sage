package upgradecheck

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// A disabled subscription with no slot and no initial connection exercises
// pg_subscription without reaching any publisher. No external infrastructure.
func inertSubscriber(t *testing.T, d liveDB) string {
	t.Helper()
	sub := "subscriber_" + randomSuffix(t)
	ident := pgx.Identifier{sub}.Sanitize()
	d.exec(t, "CREATE SUBSCRIPTION "+ident+` CONNECTION 'host=/no_publisher_fixture'
        PUBLICATION local_fixture WITH (connect=false, enabled=false,
        create_slot=false, slot_name=NONE)`)
	t.Cleanup(func() { d.exec(t, "DROP SUBSCRIPTION "+ident) })
	return sub
}

func TestPG19ProofSubscriberPrerequisites(t *testing.T) {
	d := newDBOn(t, upgradeSlotServer(t), "")
	name := inertSubscriber(t, d)
	t.Run("subscriber_only", func(t *testing.T) {
		checkSubscriber(t, d, name, 1)
		if d.major < 17 || d.major >= 19 {
			return
		}
		m := NewMonitor(d.pool, MonitorOptions{Due: func(int, time.Time) bool { return true }})
		findings, err := m.Detect(d.ctx)
		if err != nil {
			t.Fatalf("daily monitor: %v", err)
		}
		for _, f := range findings {
			if f.Detail["check"] == "U3" && f.Detail["status"] == "unknown" &&
				strings.Contains(f.Recommendation, "max_active_replication_origins") {
				return
			}
		}
		t.Fatal("subscriber preflight missing from daily findings")
	})
	createUpgradeSlot(t, d, "subslot_"+randomSuffix(t))
	t.Run("both", func(t *testing.T) { checkSubscriber(t, d, name, 2) })
}

func checkSubscriber(t *testing.T, d liveDB, name string, total int) {
	t.Helper()
	tx, in := proofInput(t, d)
	got, err := runOne(d.ctx, tx, check{"U3", "Replication", checkReplication}, in)
	if err != nil || got.Total != total || len(got.Rows) != total {
		t.Fatalf("catalog evidence missing for %d rows: %+v err=%v", total, got, err)
	}
	if in.src.major < 17 {
		want := Warn
		if total == 2 {
			want = Block
		}
		if got.Status != want {
			t.Errorf("PG%d expected %s, got %+v", in.src.major, want, got)
		}
		return
	}
	if got.Status != Unknown || !strings.Contains(got.Reason, "max_active_replication_origins") ||
		!strings.Contains(got.Reason, "pg_subscription_rel") ||
		!strings.Contains(got.Reason, "pg_replication_origin") ||
		strings.Contains(got.Reason, "wal_level=logical") ||
		(total == 2 && !strings.Contains(got.Reason, "output_plugin_libraries")) {
		t.Errorf("unverified subscriber prerequisites: %s %q", got.Status, got.Reason)
	}
	rep := Report{SourceMajor: in.src.major, Target: in.target, Checks: []Check{got}}
	plan := slotSection(rep, BriefOptions{})
	for _, item := range plan.Items {
		if item.Kind == "subscription" && item.Name == name && plan.State == SectionUnknown &&
			strings.Contains(item.Step, "origin") && !strings.Contains(item.Step, "carried by") {
			return
		}
	}
	t.Errorf("subscriber needs verification, not a promise of transfer: %+v", plan)
}

func TestPG19ProofSubscriberSurvivesSlotFailure(t *testing.T) {
	d := newDB(t, "")
	sub := inertSubscriber(t, d)
	tx, in := proofInput(t, d)
	want := Unknown
	if d.major < 17 {
		want = Warn
	}
	got := expectPartial(t, d, tx, in, check{"U3", "Replication", checkReplication},
		"pg_catalog.pg_replication_slots", want)
	if got.Total != 1 || len(got.Rows) != 1 || got.Rows[0]["subscription"] != sub ||
		!strings.Contains(strings.ToLower(got.Reason), "slot") {
		t.Fatalf("subscription or slot gap disappeared: %+v", got)
	}
}
