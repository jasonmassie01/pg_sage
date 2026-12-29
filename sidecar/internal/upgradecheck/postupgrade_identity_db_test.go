package upgradecheck

import (
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/sre/changefeed"
)

// Other integration paths cover concurrent producers, reset counters,
// timeout and restart. These cases exercise catalog changes after review.
func proposeUpgrade(t *testing.T, d liveDB, u *upgradeEngine) changeplan.Plan {
	t.Helper()
	ev := fakeEvents{events: []changefeed.Event{versionEventOf(d.upgradeEventID())}}
	res, err := newProducer(t, d, ev, nil, nil).Tick(d.ctx)
	if err != nil || len(res.Planned) != 1 {
		t.Fatalf("proposal %+v: %v", res, err)
	}
	return u.plan(t, res.Planned[0])
}

func TestPostUpgradeDB_ReplacingAReviewedRelationBlocksTheNextPhase(t *testing.T) {
	d := postUpgradeFixture(t)
	u := newUpgradeEngine(t, d)
	p := proposeUpgrade(t, d, u)
	if len(p.Steps) != 3 || p.Steps[1].FindingID == nil {
		t.Fatalf("unscoped plan %+v", p)
	}
	before := filenode(t, d, "public.notes_a")
	if _, err := u.store.Approve(d.ctx, p.ID, p.PlanHash, 7); err != nil {
		t.Fatal(err)
	}
	u.ticks(t, 1)
	requireAnalyzeCount(t, d, "public.notes", 1)
	d.exec(t, "DROP TABLE public.orders",
		"CREATE TABLE public.orders (replacement int) WITH (autovacuum_enabled=false)")
	u.ticks(t, 10)
	got := u.plan(t, p.ID)
	if got.Status != changeplan.StatusHalted || got.Steps[0].Runtime.State != changeplan.StateKept ||
		got.Steps[1].Runtime.State != changeplan.StateFailed ||
		got.Steps[1].Runtime.ActionLogID != nil || got.Steps[2].Runtime.ExecutedAt != nil ||
		filenode(t, d, "public.notes_a") != before {
		t.Fatalf("replacement must halt before dispatch: %s %+v", got.Status, got.Steps)
	}
	requireAnalyzeCount(t, d, "public.notes", 1)
	requireAnalyzeCount(t, d, "public.orders", 0)
}

func TestPostUpgradeDB_SnapshotCannotExpandToChildren(t *testing.T) {
	d := postUpgradeFixture(t)
	u := newUpgradeEngine(t, d)
	p := proposeUpgrade(t, d, u)
	if _, err := u.store.Approve(d.ctx, p.ID, p.PlanHash, 7); err != nil {
		t.Fatal(err)
	}
	d.exec(t, "CREATE TABLE public.child () INHERITS (public.notes)")
	u.ticks(t, 6)
	got := u.plan(t, p.ID)
	if got.Status != changeplan.StatusHalted || got.Steps[0].Runtime.ActionLogID != nil {
		t.Fatalf("stale inheritance checks: %+v", got)
	}
	requireAnalyzeCount(t, d, "public.notes", 0)
	requireAnalyzeCount(t, d, "public.child", 0)
	requireAnalyzeCount(t, d, "public.orders", 0)
}

func TestPostUpgradeDB_OnlyBoundRelationsWithoutLegacyInheritanceCanRun(t *testing.T) {
	d := postUpgradeFixture(t, "public.events", "public.leaf", "public.viewonly")
	d.exec(t, "CREATE TABLE public.child () INHERITS (public.notes)",
		"CREATE TABLE public.events (i int) PARTITION BY LIST(i)",
		"CREATE TABLE public.leaf PARTITION OF public.events FOR VALUES IN (1)",
		"INSERT INTO public.events VALUES (1)",
		"CREATE MATERIALIZED VIEW public.viewonly AS SELECT 1")
	ev := fakeEvents{events: []changefeed.Event{versionEventOf(d.upgradeEventID())}}
	res, err := newProducer(t, d, ev, nil, nil).Tick(d.ctx)
	if err != nil || len(res.Planned) != 1 || !strings.Contains(strings.Join(res.Operator, " "),
		"public.notes") {
		t.Fatalf("expected operator guidance on unsupported objects: %+v %v", res, err)
	}
	p := newUpgradeEngine(t, d).plan(t, res.Planned[0])
	if len(p.Steps) == 0 || p.Steps[0].ProposedSQL != "ANALYZE public.orders" {
		t.Fatalf("wrong first eligible target %+v", p.Steps)
	}
	parent := "ANALYZE public.events"
	if d.major >= 18 {
		parent = "ANALYZE ONLY public.events"
	}
	if p.RefreshCount() != 4 || p.Steps[3].ProposedSQL != parent ||
		!p.Scope.UpgradeTargets[3].Parent {
		t.Fatalf("want four refresh targets with the partitioned parent last: %+v", p.Steps)
	}
	checkBoundRefresh(t, d, p, parent)
}

func checkBoundRefresh(t *testing.T, d liveDB, p changeplan.Plan, parent string) {
	t.Helper()
	seen := map[string]bool{}
	for _, s := range p.Steps {
		if s.ActionType != "analyze_table" {
			continue
		}
		var matches bool
		err := d.pool.QueryRow(d.ctx, `SELECT f.detail->>'analyze_relid'=c.oid::text
			AND f.detail->>'analyze_dbid'=d.oid::text
			AND f.detail->>'analyze_node'=c.relfilenode::text
			AND (c.relkind IN ('p','m') OR (c.relkind='r' AND NOT EXISTS
				(SELECT FROM pg_inherits WHERE inhparent=c.oid)))
			FROM sage.findings f, pg_class c, pg_database d
			WHERE f.id=$1 AND c.oid=to_regclass($2) AND d.datname=current_database()`,
			s.FindingID, strings.TrimPrefix(strings.TrimPrefix(
				s.ProposedSQL, "ANALYZE "), "ONLY ")).Scan(&matches)
		if err != nil || !matches {
			t.Fatalf("mismatched action %q %v", s.ProposedSQL, err)
		}
		seen[s.ProposedSQL] = true
	}
	for _, name := range []string{parent, "ANALYZE public.leaf", "ANALYZE public.viewonly"} {
		if !seen[name] {
			t.Errorf("missing reviewed refresh for %s", name)
		}
	}
	if seen["ANALYZE public.notes"] {
		t.Fatal("legacy inheritance targets require separate review")
	}
}
