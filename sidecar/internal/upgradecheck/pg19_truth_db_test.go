package upgradecheck

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// Deny only by using an unprivileged role on a fresh database. No grants
// change and the pool disappears before the fixture role is removed.
func TestPG19TruthLimitedBrief(t *testing.T) {
	testdb.SkipUnlessLive(t)
	// Closed templates in other test packages are real cluster-wide blockers.
	d := newDBOn(t, testdb.Exclusive(t, "isolate the upgrade blocker count"), "")
	role := pgx.Identifier{"limited_" + randomSuffix(t)}.Sanitize()
	d.exec(t, "CREATE ROLE "+role+" NOLOGIN")
	t.Cleanup(func() { d.exec(t, "DROP ROLE "+role) })
	cfg := d.cfg.Copy()
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		_, err := c.Exec(ctx, "SET ROLE "+role)
		return err
	}
	pool, err := pgxpool.NewWithConfig(d.ctx, cfg)
	if err != nil {
		t.Fatal("new restricted test pool")
	}
	t.Cleanup(pool.Close)
	if d.major >= 19 {
		restricted := d
		restricted.pool = pool
		tx, in := proofInput(t, restricted)
		c, err := runOne(d.ctx, tx, check{"U6", "Settings", checkSettings}, in)
		if err != nil || c.Status != Unknown || c.SQLState != "42501" {
			t.Fatalf("PG19 catalog control: %+v err=%v", c, err)
		}
		requireHonestBrief(t, newBrief(truthReport(c, PGUpgrade), briefFacts{}, BriefOptions{}), 0)
		return
	}
	b, err := BuildBrief(d.ctx, pool, Target{Major: 19, Provider: "self-managed"}, BriefOptions{})
	if err != nil || b.Settings == nil || b.Settings.Status != Unknown ||
		b.Settings.SQLState != "42501" {
		t.Fatalf("expected an unverified file read, got %+v err=%v", b.Settings, err)
	}
	confirmed := 0
	if checksumsOff(t, d) {
		confirmed = 1
	}
	requireHonestBrief(t, b, confirmed)
}

func TestPG19TruthSubscriberCatalog(t *testing.T) {
	d := newDBOn(t, upgradeSlotServer(t), "")
	name := inertSubscriber(t, d)
	slot := "proof_" + randomSuffix(t)
	createUpgradeSlot(t, d, slot)
	tx, in := proofInput(t, d)
	c, err := runOne(d.ctx, tx, check{"U3", "Replication", checkReplication}, in)
	if err != nil || c.Total != 2 {
		t.Fatalf("subscriber and slot: %+v err=%v", c, err)
	}
	rep := Report{SourceMajor: in.src.major, Target: in.target, Checks: []Check{c}}
	b := newBrief(rep, briefFacts{}, BriefOptions{})
	plan := b.SlotPlan
	if d.major >= 17 && (plan.State != SectionUnknown || !strings.Contains(plan.Reason,
		"output_plugin_libraries")) {
		t.Errorf("PG%d to 19 destination must be verified: %+v", d.major, plan)
	}
	detail := strings.ToLower(stepIndex(t, b, "slot_plan").Detail)
	if len(plan.Items) != 2 || !strings.Contains(detail, name) || !strings.Contains(detail, slot) ||
		!strings.Contains(detail, "disabled") || strings.Contains(detail, "no_publisher_fixture") {
		t.Fatalf("lost disabled state or disclosed connection info: %q", detail)
	}
}

func TestPG19TruthSubscriptionHistory(t *testing.T) {
	d := newDB(t, "")
	if err := schema.Bootstrap(d.ctx, d.pool); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	for i, state := range []string{"false", "false", "true"} {
		b := subscriptionBrief(t, PGUpgrade, state)
		b.Database = d.name
		b.Hash = briefHash(b)
		stored, err := StoreBrief(d.ctx, d.pool, b)
		if err != nil || stored.Stored != (i != 1) || stored.Hash != b.Hash {
			t.Fatalf("step %d state=%s stored=%+v err=%v", i, state, stored, err)
		}
	}
	if count := briefRows(t, d); count != 2 {
		t.Errorf("two states stored %d rows", count)
	}
}
