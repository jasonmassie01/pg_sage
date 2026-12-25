package upgradecheck

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/changeplan"
)

// The same approver can access the regular Actions page. A post-upgrade
// finding cannot run there before approval or while another step is due.
func TestPostUpgradeDB_NoDirectActionBypassesThePlan(t *testing.T) {
	d := postUpgradeFixture(t)
	u := newUpgradeEngine(t, d)
	p := proposeUpgrade(t, d, u)
	before := filenode(t, d, "public.notes_a")
	person := 7
	for i, s := range p.Steps {
		if i == 1 {
			if _, err := u.store.Approve(d.ctx, p.ID, p.PlanHash, person); err != nil {
				t.Fatal(err)
			}
		}
		id, err := u.manual.ExecuteManual(d.ctx, int(*s.FindingID),
			s.ProposedSQL, s.RollbackSQL, &person)
		if id != 0 || err == nil || !strings.Contains(err.Error(), "upgrade plan") {
			t.Errorf("standalone step %d needs its upgrade plan, got %d %v", i+1, id, err)
		}
	}
	if filenode(t, d, "public.notes_a") != before {
		t.Fatal("standalone action rebuilt the index early")
	}
	requireAnalyzeCount(t, d, "public.notes", 0)
	requireAnalyzeCount(t, d, "public.orders", 0)
}

func TestPostUpgradeDB_ChangedIndexDoesNotInheritApproval(t *testing.T) {
	d := postUpgradeFixture(t)
	u := newUpgradeEngine(t, d)
	p := proposeUpgrade(t, d, u)
	if _, err := u.store.Approve(d.ctx, p.ID, p.PlanHash, 7); err != nil {
		t.Fatal(err)
	}
	d.exec(t, "DROP INDEX public.notes_a", "CREATE INDEX notes_a ON public.orders(id)")
	before := filenode(t, d, "public.notes_a")
	u.ticks(t, 14)
	got := u.plan(t, p.ID)
	if got.Status != changeplan.StatusHalted || got.Steps[2].Runtime.ActionLogID != nil ||
		got.Steps[2].Runtime.State != changeplan.StateFailed ||
		filenode(t, d, "public.notes_a") != before {
		t.Fatalf("expected withheld index for changed identity: %s %+v",
			got.Status, got.Steps[2].Runtime)
	}
	requireAnalyzeCount(t, d, "public.notes", 1)
	requireAnalyzeCount(t, d, "public.orders", 1)
}

func TestPostUpgradeDB_ErasedFindingDetailCannotDowngradeApproval(t *testing.T) {
	d := postUpgradeFixture(t)
	u := newUpgradeEngine(t, d)
	p := proposeUpgrade(t, d, u)
	if _, err := u.store.Approve(d.ctx, p.ID, p.PlanHash, 7); err != nil {
		t.Fatal(err)
	}
	tag, err := d.pool.Exec(d.ctx, "UPDATE sage.findings SET detail='{}' WHERE id=$1",
		p.Steps[0].FindingID)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("alter finding detail: %v %v", tag, err)
	}
	u.ticks(t, 3)
	got := u.plan(t, p.ID)
	if got.Status != changeplan.StatusHalted || got.Steps[0].Runtime.ActionLogID != nil ||
		got.Steps[0].Runtime.State != changeplan.StateFailed ||
		!strings.Contains(got.Steps[0].Runtime.StateReason, "upgrade plan") {
		t.Fatalf("expected fresh review before SQL: %s %+v", got.Status, got.Steps[0].Runtime)
	}
	requireAnalyzeCount(t, d, "public.notes", 0)
}

func TestPostUpgradeBuild_ScopePinsEveryPhysicalTarget(t *testing.T) {
	p := withFindings(buildPostUpgrade(baseInput()).Plan)
	original := changeplan.PlanHash(p)
	swap := p
	swap.DatabaseID = ptrTo(*p.DatabaseID + 1)
	if changeplan.PlanHash(swap) == original {
		t.Error("a different registered database inherited approval")
	}
	swap = p
	swap.OriginRef += "other"
	if changeplan.PlanHash(swap) == original {
		t.Error("a different upgrade inherited approval")
	}
	assertUpgradeScope(t, p, original)
}

func assertUpgradeScope(t *testing.T, p changeplan.Plan, original string) {
	t.Helper()
	var swap changeplan.Plan
	data, err := json.Marshal(p.Scope)
	if err != nil {
		t.Fatal(err)
	}
	var scope struct {
		Targets []map[string]uint32 `json:"upgrade_targets"`
	}
	if err := json.Unmarshal(data, &scope); err != nil || len(scope.Targets) != len(p.Steps) {
		t.Fatalf("expected one target per step in %s (%v)", data, err)
	}
	for i, target := range scope.Targets {
		for _, k := range []string{"database_oid", "relation_oid", "relfilenode"} {
			if target[k] == 0 {
				t.Fatalf("missing %s on target %d", k, i+1)
			}
			target[k]++
			raw, err := json.Marshal(scope)
			if err != nil {
				t.Fatal(err)
			}
			var changed changeplan.Scope
			if err := json.Unmarshal(raw, &changed); err != nil {
				t.Fatal(err)
			}
			swap = p
			swap.Scope = changed
			swap.Scope.Objects = p.Scope.Objects
			swap.Scope.QueryIDs = p.Scope.QueryIDs
			if changeplan.PlanHash(swap) == original {
				t.Errorf("changed %s on step %d inherited approval", k, i+1)
			}
			target[k]--
		}
	}
}
