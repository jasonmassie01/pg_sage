package upgradecheck

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

type publisherCapacity struct {
	wal                    string
	maxSlots, maxSenders   int
	usedSlots, usedSenders int
}

func sourceCapacity(t *testing.T, d liveDB) publisherCapacity {
	t.Helper()
	var p publisherCapacity
	err := d.pool.QueryRow(d.ctx, `SELECT current_setting('wal_level'),
       current_setting('max_replication_slots')::int, current_setting('max_wal_senders')::int,
       (SELECT count(*) FROM pg_catalog.pg_replication_slots),
       (SELECT count(*) FROM pg_catalog.pg_stat_replication)`).Scan(
		&p.wal, &p.maxSlots, &p.maxSenders, &p.usedSlots, &p.usedSenders)
	if err != nil {
		t.Fatalf("read actual publisher configuration: %v", err)
	}
	t.Logf("PG%d publisher wal_level=%s slots=%d/%d senders=%d/%d", d.major,
		p.wal, p.usedSlots, p.maxSlots, p.usedSenders, p.maxSenders)
	return p
}

func (p publisherCapacity) cannotPublish(major int) bool {
	if p.wal != "logical" && !(major >= 19 && p.wal == "replica") {
		return true
	}
	return p.usedSlots >= p.maxSlots || p.usedSenders >= p.maxSenders
}

// Use an actual source with no local slots. PG19 is a catalog-only control.
// Publisher readiness is independent of whether an existing slot must migrate.
func TestPG19ScopePublisher(t *testing.T) {
	d := newDB(t, "")
	capacity := sourceCapacity(t, d)
	for _, method := range []string{Logical, BlueGreen, PGUpgrade} {
		c, b := publisherResults(t, d, method)
		if c.Total != 0 || len(c.Rows) != 0 || len(b.SlotPlan.Items) != 0 {
			t.Fatalf("%s invented inventory: %+v %+v", method, c, b.SlotPlan)
		}
		if method == PGUpgrade {
			if c.Status != Pass || c.Incomplete || b.SlotPlan.State != SectionKnown {
				t.Errorf("in-place move did not need a publisher: %+v %+v", c, b.SlotPlan)
			}
			continue
		}
		blocked := capacity.cannotPublish(d.major)
		hasBlock := slices.ContainsFunc(b.Blockers.Items, func(v Blocker) bool {
			return v.Check == "U3"
		})
		if (c.Status == Block) != blocked || c.Status == Pass || !c.Incomplete ||
			b.SlotPlan.State != SectionUnknown || !slices.Contains(b.Blockers.Unknown, "U3") ||
			hasBlock != blocked {
			t.Errorf("%s source=%+v: U3=%+v brief=%+v", method, capacity, c, b.Blockers)
		}
		for _, want := range []string{"wal_level=" + capacity.wal,
			fmt.Sprintf("max_replication_slots=%d", capacity.maxSlots),
			fmt.Sprintf("max_wal_senders=%d", capacity.maxSenders), "subscriber"} {
			if !strings.Contains(c.Reason, want) ||
				!strings.Contains(stepIndex(t, b, "slot_plan").Detail, want) {
				t.Errorf("%s missing %q in report or handoff: %+v %+v", method, want, c, b.SlotPlan)
			}
		}
	}
}

func publisherResults(t *testing.T, d liveDB, method string) (Check, Brief) {
	t.Helper()
	if d.major >= 19 {
		tx, in := currentCatalog(t, d)
		in.target.Method = method
		c, err := runOne(d.ctx, tx, checks()[2], in)
		if err != nil {
			t.Fatal(err)
		}
		return c, newBrief(truthReport(c, method), briefFacts{}, BriefOptions{})
	}
	target := Target{Major: 19, Provider: "self-managed", Method: method}
	r, err := Run(d.ctx, d.pool, target, Options{})
	if err != nil {
		t.Fatal(err)
	}
	b, err := BuildBrief(d.ctx, d.pool, target, BriefOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return mustCheck(t, r, "U3"), b
}

func TestPG19ScopePublisherPartialEvidence(t *testing.T) {
	d := newDB(t, "")
	capacity := sourceCapacity(t, d)
	tx, in := currentCatalog(t, d)
	in.target.Method = Logical
	c, err := runOne(d.ctx, missingCatalog{tx, "pg_catalog.pg_stat_replication"}, checks()[2], in)
	if err != nil || !c.Incomplete || c.Status == Pass || c.SQLState != "42P01" ||
		!strings.Contains(c.Reason, "wal_level="+capacity.wal) ||
		!strings.Contains(c.Reason, "max_replication_slots=") ||
		strings.Contains(c.Reason, "fixture_missing_upgrade_relation") {
		t.Errorf("sender read failure erased evidence: %+v err=%v", c, err)
	}
	if capacity.maxSlots == 0 && c.Status != Block {
		t.Errorf("zero slots still blocks the publisher: %+v", c)
	}
}
