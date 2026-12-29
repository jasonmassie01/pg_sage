package upgradecheck

import (
	"errors"
	"testing"

	"github.com/pg-sage/sidecar/internal/findingcat"
	"github.com/pg-sage/sidecar/internal/sre/changefeed"
)

func TestPostUpgradeBuild_ManualMaintenanceIsAdvisoryOnly(t *testing.T) {
	c, ok := findingcat.Lookup("post_upgrade_review")
	if !ok || len(c.Actions) != 0 || c.Producer != "upgradecheck" || c.Subsystem != "migration" {
		t.Fatalf("unexpected manual review authority %+v", c)
	}
	plan, ok := findingcat.Lookup("post_upgrade")
	if !ok || len(plan.Actions) != 2 {
		t.Fatalf("unexpected plan authority %+v", plan)
	}
}

func TestPostUpgradeDB_NewEvidenceSupersedesManualCheckOnlyAfterProposal(t *testing.T) {
	d := postUpgradeFixture(t)
	ev := fakeEvents{events: []changefeed.Event{versionEventOf(d.upgradeEventID())}}
	p := newProducer(t, d, ev, nil, nil)
	// Withhold the statistics phase and the rebuild. A later policy change
	// still needs a durable new proposal before the first notice can be retired.
	d.exec(t, "DROP INDEX public.notes_a")
	p.opts.MaxTableBytes = 1
	first, err := p.Tick(d.ctx)
	if err != nil || len(first.Planned) != 0 || len(first.Operator) == 0 {
		t.Fatalf("no eligible tables expected: %+v %v", first, err)
	}
	const open = `SELECT count(*) FROM sage.findings WHERE category='post_upgrade_review'
        AND detail->>'change'=$1 AND status='open' AND occurrence_count=1
        AND recommended_sql='' AND action_log_id IS NULL`
	if countRows(t, d, open, d.upgradeEventID()) != 1 || openPostUpgradeFindings(t, d) != 0 {
		t.Fatal("expected only operator guidance")
	}
	down := errors.New("cannot save plan")
	_, err = newProducer(t, d, ev, failingPlans{err: down}, nil).Tick(d.ctx)
	if !errors.Is(err, down) || countRows(t, d, open, d.upgradeEventID()) != 1 {
		t.Fatalf("losing proposal lost manual guidance: %v", err)
	}
	retry := newProducer(t, d, ev, nil, nil)
	out, err := retry.Tick(d.ctx)
	if err != nil || len(out.Planned) != 1 || openPostUpgradeFindings(t, d) != 2 {
		t.Fatalf("expected one plan with 2 table findings: %+v %v", out, err)
	}
	if d.major >= 18 {
		requireTransferReview(t, d, out.Planned[0])
	} else {
		if countRows(t, d, open, d.upgradeEventID()) != 0 {
			t.Fatal("the earlier exclusions still appear after the proposal")
		}
		requireSuperseded(t, d, out.Planned[0])
	}
	requireAnalyzeCount(t, d, "public.notes", 0)
	requireAnalyzeCount(t, d, "public.orders", 0)
}

func requireTransferReview(t *testing.T, d liveDB, planID int64) {
	t.Helper()
	n := countRows(t, d, `SELECT count(*) FROM sage.findings
        WHERE category='post_upgrade_review' AND status='open' AND occurrence_count=1
        AND action_log_id IS NULL AND recommended_sql='' AND detail->>'change'=$1
        AND (detail->>'proposal_id')::bigint=$2 AND detail->>'planned_steps'='2'
        AND detail->>'work' LIKE '%--no-statistics%'
        AND detail->>'work' ILIKE '%text inventory%'
        AND detail->>'work' NOT LIKE '%analyze_max_table_mb%'
        AND detail->>'work' NOT LIKE '%public.orders%'
        AND detail->>'work' NOT LIKE '%public.notes%'`, d.upgradeEventID(), planID)
	if n != 1 {
		t.Fatalf("expected one transfer check with obsolete exclusions removed, got %d", n)
	}
}

func requireSuperseded(t *testing.T, d liveDB, planID int64) {
	t.Helper()
	n := countRows(t, d, `SELECT count(*) FROM sage.findings
        WHERE category='post_upgrade_review' AND status='resolved' AND resolved_at IS NOT NULL
        AND action_log_id IS NULL AND recommended_sql='' AND detail->>'change'=$1
        AND detail->>'resolved_reason'='superseded_by_proposal'
        AND (detail->>'proposal_id')::bigint=$2 AND occurrence_count=1`,
		d.upgradeEventID(), planID)
	if n != 1 {
		t.Fatalf("wrong proposal attribution: %d", n)
	}
}

func TestPostUpgradeDB_ReorderedObservationsHonorResolution(t *testing.T) {
	d := postUpgradeStore(t)
	first := versionEventOf("version:major:170002->180002@2026-11-02T03:04:00Z")
	second := versionEventOf("version:major:170002->180002@2026-11-02T03:09:00Z")
	p := newProducer(t, d, fakeEvents{events: []changefeed.Event{first, second}}, nil, nil)
	if _, err := p.Tick(d.ctx); err != nil {
		t.Fatal(err)
	}
	d.exec(t, "UPDATE sage.findings SET status='resolved',resolved_at=now() "+
		"WHERE category='post_upgrade_review'")
	p = newProducer(t, d, fakeEvents{events: []changefeed.Event{second, first}}, nil, nil)
	if _, err := p.Tick(d.ctx); err != nil {
		t.Fatal(err)
	}
	n := countRows(t, d, "SELECT count(*) FROM sage.findings WHERE category='post_upgrade_review'")
	if n != 1 || countRows(t, d, "SELECT count(*) FROM sage.findings "+
		"WHERE category='post_upgrade_review' AND status='open'") != 0 {
		t.Fatalf("a second observation reopened the same version, %d reviews", n)
	}
}

func TestPostUpgradeDB_RecoverInterruptedNoticeAfterPlanCommit(t *testing.T) {
	d := postUpgradeFixture(t)
	ev := fakeEvents{events: []changefeed.Event{versionEventOf(d.upgradeEventID())}}
	p := newProducer(t, d, ev, nil, nil)
	out, err := p.Tick(d.ctx)
	if err != nil || len(out.Planned) != 1 {
		t.Fatalf("create plan: %+v %v", out, err)
	}
	// Simulate a legacy pending receipt with no remaining manual work.
	// Starting on PG18 a fresh transfer check can already occupy this key.
	// The mixed case above verifies that the real transfer check survives.
	_, err = d.pool.Exec(d.ctx, `INSERT INTO sage.findings(
        category,severity,object_type,object_identifier,title,detail,recommendation,
        recommended_sql,rollback_sql,status,last_seen,occurrence_count)
        VALUES ('post_upgrade_review','warning','database','manual upgrade review '||$1::int,
        'Check earlier work', jsonb_build_object('operator_only',true,'awaiting_proposal',true,
        'change',$2::text),'Review','','','open',now(),1)
        ON CONFLICT (category,object_identifier) WHERE status='open'
        DO UPDATE SET detail=excluded.detail, title=excluded.title,
        recommendation=excluded.recommendation`, d.major*10000+2, d.upgradeEventID())
	if err != nil {
		t.Fatalf("simulate a pending receipt: %v", err)
	}
	again, err := p.Tick(d.ctx)
	if err != nil || len(again.Existing) != 1 || again.Existing[0] != out.Planned[0] ||
		len(again.Planned) != 0 || postUpgradePlans(t, d) != 1 {
		t.Fatalf("replayed plan: %+v %v", again, err)
	}
	requireSuperseded(t, d, out.Planned[0])
	requireAnalyzeCount(t, d, "public.notes", 0)
}
