package upgradecheck

import (
	"fmt"
	"testing"

	"github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/sre/changefeed"
)

// Match the event to the live server to exercise both variants on the
// supported database matrix. The original brief ranks the parent first.
func TestPostUpgradeDB_ParentRunsLastOnItsVersion(t *testing.T) {
	d := postUpgradeStore(t)
	prepareUpgradeFixture(t, d, 13, d.major, "public.events", "public.leaf")
	d.exec(t, "CREATE TABLE public.events (k int) PARTITION BY LIST(k)",
		"CREATE TABLE public.leaf PARTITION OF public.events FOR VALUES IN (1) "+
			"WITH (autovacuum_enabled = false)",
		"INSERT INTO public.leaf VALUES(1),(1)")
	event := fmt.Sprintf("version:major:130010->%d0002@2026-11-02T03:04:00Z", d.major)
	ev := fakeEvents{events: []changefeed.Event{versionEventOf(event)}}
	res, err := newProducer(t, d, ev, nil, nil).Tick(d.ctx)
	if err != nil || len(res.Planned) != 1 {
		t.Fatalf("parent approval not proposed: %+v %v", res, err)
	}
	p, err := changeplan.NewStore(d.pool).Get(d.ctx, res.Planned[0])
	if err != nil || p.RefreshCount() < 2 {
		t.Fatalf("missing parent or leaf: %d, %v", p.RefreshCount(), err)
	}
	want := "ANALYZE public.events"
	if d.major >= 18 {
		want = "ANALYZE ONLY public.events"
	}
	i := p.RefreshCount() - 1
	if p.Steps[i].ProposedSQL != want || !p.Scope.UpgradeTargets[i].Parent ||
		p.Steps[i-1].ProposedSQL != "ANALYZE public.leaf" || p.Scope.UpgradeTargets[i-1].Parent ||
		p.Scope.UpgradeTargets[i].Relation == p.Scope.UpgradeTargets[i-1].Relation {
		t.Fatalf("unexpected scope or order for PostgreSQL %d: %+v", d.major, p.Steps)
	}
}

// No shared state. The fixture above must never authorize an unrelated move.
func TestPostUpgradeParentBriefSource(t *testing.T) {
	for _, target := range []int{17, 18, 19} {
		b := Brief{Database: "db", Target: BriefVersion{Major: target}}
		ch := VersionChange{Old: 130010, New: target*10000 + 2}
		if b.matchesMove("db", ch) != (target < 18) {
			t.Errorf("missing source decision on PG%d", target)
		}
		b.Source.Major = 14
		if b.matchesMove("db", ch) {
			t.Errorf("accepted an unrelated source for PG%d", target)
		}
		b.Source.Major = 13
		if !b.matchesMove("db", ch) || b.matchesMove("other", ch) {
			t.Errorf("database scope mismatch on PG%d", target)
		}
		b.Target.Major++
		if b.matchesMove("db", ch) {
			t.Errorf("accepted an unrelated target for PG%d", target)
		}
	}
}
