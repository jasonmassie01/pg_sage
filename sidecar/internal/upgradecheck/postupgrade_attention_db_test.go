package upgradecheck

import (
	"context"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/sre/changefeed"
)

// A version event is replayed for a week. Missing executable work must not
// make the manual check disappear, multiply, or reopen after resolution.
func TestPostUpgradeDB_ManualTransferCheckIsVisibleOnce(t *testing.T) {
	d := postUpgradeStore(t)
	id := "version:major:170002->180002@2026-11-02T03:04:00Z"
	ev := fakeEvents{events: []changefeed.Event{versionEventOf(id)}}
	p := newProducer(t, d, ev, nil, nil)
	for range 2 {
		r, err := p.Tick(d.ctx)
		if err != nil || len(r.Planned) > 0 || len(r.Skipped) != 1 {
			t.Fatalf("missing statistics guidance: %+v %v", r, err)
		}
	}
	if n := countRows(t, d, `SELECT count(*) FROM sage.findings
        WHERE status='open' AND category='post_upgrade_review' AND occurrence_count=1
        AND detail->>'change'=$1 AND detail->>'operator_only'='true'
        AND recommendation LIKE '%--no-statistics%' AND recommended_sql=''
        AND action_log_id IS NULL`, id); n != 1 {
		t.Fatalf("want one visible non-executable statistics review, got %d", n)
	}
	d.exec(t, "UPDATE sage.findings SET status='resolved',resolved_at=now() "+
		"WHERE category='post_upgrade_review'")
	if _, err := p.Tick(d.ctx); err != nil {
		t.Fatal(err)
	}
	if openPostUpgradeFindings(t, d) != 0 || postUpgradePlans(t, d) != 0 ||
		countRows(t, d, `SELECT count(*) FROM sage.findings
            WHERE category='post_upgrade_review' AND status='resolved'`) != 1 ||
		countRows(t, d, `SELECT count(*) FROM sage.findings
            WHERE category='post_upgrade_review'`) != 1 {
		t.Fatal("replayed version event reopened manual work or generated SQL")
	}
}

// The handoff survives even when the generated plan can cover another table.
func TestPostUpgradeDB_PartialPlanIdentifiesManualWork(t *testing.T) {
	d := postUpgradeFixture(t)
	d.exec(t, "CREATE TABLE public.events (k int) PARTITION BY LIST(k)",
		"CREATE TABLE public.bucket PARTITION OF public.events FOR VALUES IN (1)",
		"INSERT INTO public.events VALUES (1)")
	ev := fakeEvents{events: []changefeed.Event{versionEventOf(d.upgradeEventID())}}
	p := newProducer(t, d, ev, nil, nil)
	out, err := p.Tick(d.ctx)
	if err != nil || len(out.Planned) != 1 || len(out.Operator) == 0 {
		t.Fatalf("expected mixed eligibility %+v %v", out, err)
	}
	if n := countRows(t, d, `SELECT count(*) FROM sage.findings f
        WHERE f.category='post_upgrade_review' AND f.status='open' AND f.recommended_sql=''
        AND f.detail->>'operator_only'='true' AND f.detail->>'change'=$1
        AND f.recommendation LIKE '%no target queries%' AND f.recommendation LIKE '%public.events%'
        AND NOT EXISTS (SELECT FROM sage.plan_step s WHERE s.finding_id=f.id)`,
		d.upgradeEventID()); n != 1 {
		t.Fatalf("expected separate actionable guidance on public.events: %d", n)
	}
	if openPostUpgradeFindings(t, d) != 3 || postUpgradePlans(t, d) != 1 {
		t.Fatal("manual guidance changed the approved scope")
	}
	if countRows(t, d, `SELECT count(*) FROM sage.plan_step
		WHERE proposed_sql LIKE '%public.events%'`) != 0 {
		t.Fatal("queued a partitioned table with no verification targets")
	}
	requireAnalyzeCount(t, d, "public.notes", 0)
}

func TestPostUpgradeBuild_OperatorAdviceDoesNotEmbedAShellArgument(t *testing.T) {
	in := baseInput()
	in.Database = "orders with spaces"
	in.Tables[0].CanMaintain = false
	d := buildPostUpgrade(in)
	advice := strings.Join(d.Operator, " ")
	if !strings.Contains(advice, "vacuumdb --analyze-in-stages") ||
		!strings.Contains(advice, in.Tables[0].Name) || strings.Contains(advice, "--dbname=") ||
		strings.Contains(advice, "ANALYZE every table") {
		t.Fatalf("review only the named objects using an approved connection: %q", advice)
	}
}

// Simulate a plan already stored under the pre-identity hash. It remains
// inspectable but has no authority to dispatch even a single valid statement.
type oldUpgradeStore struct{ inner PlanCreator }

func (s oldUpgradeStore) Create(ctx context.Context, p changeplan.Plan, r changeplan.Resolver) (
	changeplan.Plan, error) {
	p.Scope.UpgradeTargets = nil
	return s.inner.Create(ctx, p, r)
}

func TestPostUpgradeDB_PreIdentityApprovalsCannotDispatch(t *testing.T) {
	d := postUpgradeFixture(t)
	u := newUpgradeEngine(t, d)
	ev := fakeEvents{events: []changefeed.Event{versionEventOf(d.upgradeEventID())}}
	out, err := newProducer(t, d, ev, oldUpgradeStore{u.store}, nil).Tick(d.ctx)
	if err != nil || len(out.Planned) != 1 {
		t.Fatalf("legacy proposal %+v %v", out, err)
	}
	p := u.plan(t, out.Planned[0])
	if _, err = u.store.Approve(d.ctx, p.ID, p.PlanHash, 7); err != nil {
		t.Fatal(err)
	}
	u.ticks(t, 5)
	got := u.plan(t, p.ID)
	if got.Status != changeplan.StatusHalted || got.PlanHash != p.PlanHash ||
		len(got.Scope.UpgradeTargets) != 0 || got.Steps[0].Runtime.ActionLogID != nil ||
		countRows(t, d, "SELECT count(*) FROM sage.execution_attempt") != 0 {
		t.Fatalf("legacy plan must be preserved for fresh review: %s %+v",
			got.Status, got.Steps[0].Runtime)
	}
	requireAnalyzeCount(t, d, "public.notes", 0)
	requireAnalyzeCount(t, d, "public.orders", 0)
}
