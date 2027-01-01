package upgradecheck

import (
	"strings"
	"testing"
)

// Freeze the wording from the earlier private reader. The table
// and text inventory are supplied. Recovery reads real stored findings.
const oldRoutingCheck = `Check "public.earlier". On an upgraded copy, compare query results ` +
	"with partition pruning on and off. Verify row routing before cutover."

func TestPG19PartitionRecovery(t *testing.T) {
	for _, mode := range []string{"full", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			d := currentMajorStore(t)
			interruptPartitionHandoff(t, d, mode == "legacy")
			var firstShort, firstWork string
			for tick := range 2 {
				result, err := newProducer(t, d, fakeEvents{}, nil, nil).Tick(d.ctx)
				if err != nil || len(result.Planned)+len(result.Existing) != 0 ||
					postUpgradePlans(t, d) != 0 {
					t.Fatalf("empty feed tick %d: %+v %v", tick, result, err)
				}
				short, work := storedPartitionAdvice(t, d)
				checkRecoveredPartition(t, d, short, work, mode == "legacy")
				if tick == 0 {
					firstShort, firstWork = short, work
				} else if firstShort != short || firstWork != work {
					t.Errorf("second empty tick changed the notice: %q / %q", short, work)
				}
			}
		})
	}
}

func interruptPartitionHandoff(t *testing.T, d liveDB, legacy bool) {
	t.Helper()
	event, ok := VersionChangeOf(versionEventOf(keyEvent(19)))
	if !ok {
		t.Fatal("invalid fixture event")
	}
	in := postUpgradeInput{Database: d.name, Change: event, Tables: baseInput().Tables[:1]}
	in.Tables[0].NeedsRefresh = true
	old := buildPostUpgrade(in)
	if legacy {
		old.Operator = append([]string{oldRoutingCheck}, old.Operator...)
	}
	conn, err := d.pool.Acquire(d.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if err := recordUpgradeReview(d.ctx, conn, in, old); err != nil {
		t.Fatal(err)
	}
	prior, work := storedPartitionAdvice(t, d)
	if !strings.Contains(work, "public.small") || !strings.Contains(prior, "incomplete") ||
		strings.Contains(prior, "before cutover") != legacy ||
		(!legacy && !strings.Contains(prior, "public.small")) {
		t.Fatalf("unexpected prior review: %q / %q", prior, work)
	}
	in.Fallback = []int64{99}
	in.LiveText = &ReindexSection{Section: Section{State: SectionUnknown},
		InventoryComplete: true, ReviewTotal: 3, Review: []TextReview{
			{Name: "public.a_child", Kind: "materialized view"},
			{Name: "public.routed", Kind: "partition key"},
			{Name: "public.z_parent", Kind: "materialized view"},
		}}
	replacement := buildPostUpgrade(in)
	if len(replacement.Plan.Steps) != 1 ||
		replacement.Plan.Steps[0].ProposedSQL != "ANALYZE public.small" {
		t.Fatalf("missing the pending proposal: %+v", replacement.Plan.Steps)
	}
	if err := recordUpgradeReview(d.ctx, conn, in, replacement); err != nil {
		t.Fatal(err)
	}
	// Simulate interruption immediately before plan storage.
	requirePendingPartition(t, d, prior)
}

func requirePendingPartition(t *testing.T, d liveDB, prior string) {
	t.Helper()
	const pending = `SELECT count(*) FROM sage.findings
        WHERE category='post_upgrade_review' AND status='open' AND recommendation=$1
          AND detail->>'planned_steps'='0' AND detail#>>'{pending_review,detail,planned_steps}'='1'
          AND detail#>>'{pending_review,recommendation}' LIKE '%public.routed%'
          AND detail#>>'{pending_review,recommendation}' LIKE '%public.a_child%'`
	if countRows(t, d, pending, prior) != 1 || postUpgradePlans(t, d) != 0 {
		t.Fatal("replacement did not preserve the prior review until plan storage")
	}
}

func checkRecoveredPartition(t *testing.T, d liveDB, short, work string, legacy bool) {
	t.Helper()
	const settled = `SELECT count(*) FROM sage.findings
        WHERE category='post_upgrade_review' AND status='open' AND recommended_sql=''
          AND detail->>'planned_steps'='0' AND NOT (detail ? 'pending_review')
          AND NOT (detail ? 'proposal_id') AND NOT (detail ? 'awaiting_proposal')`
	if countRows(t, d, settled) != 1 || strings.Count(work, "public.small") != 1 ||
		strings.Count(work, "public.z_parent") != 1 ||
		strings.Contains(work, "public.earlier") != legacy {
		t.Errorf("lost previous or pending work: %q", work)
	}
	for _, msg := range []string{short, work} {
		requireCurrentRouting(t, msg)
		requireViewOrder(t, msg)
		if strings.Count(msg, "public.routed") != 1 || strings.Count(msg, "public.a_child") != 1 ||
			!strings.Contains(msg, "incomplete") || !strings.Contains(msg, "application-maintained") {
			t.Errorf("missing comparison or scope on recovery: %q", msg)
		}
	}
}
