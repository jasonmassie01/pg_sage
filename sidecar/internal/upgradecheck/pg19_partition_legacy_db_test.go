package upgradecheck

import (
	"strings"
	"testing"
)

// Exact single-object instructions and separate scope from 26df4af86.
const (
	legacyScope = "Check indirect and application-maintained text separately."
	legacyGap   = "The text inventory for PostgreSQL 18 to 19 is incomplete. " +
		"Check search indexes, stored values and text expressions before relying " +
		"on results. PostgreSQL 19 character classification can change " +
		"full text search, trigram and phonetic matches."
	legacyKey = `Check "public.routed". On an upgraded copy, compare query results ` +
		"with partition pruning on and off. Verify row routing before cutover."
	legacyView = "Compare stored rows with the defining query on an upgraded copy before refreshing."
	priorView  = `Check "public.a_child". ` + legacyView
	priorTable = "Review the earlier maintenance for public.orders."
	otherNote  = `Check "public.a_child". Compare the saved totals with the operator's notes.`
)

// The inventory and version change are supplied. The old review, interruption
// and both recovery reads use the same isolated database across fresh producers.
func TestPG19PartitionLegacyReplacement(t *testing.T) {
	for _, mode := range []string{"current pending", "split pending"} {
		t.Run(mode, func(t *testing.T) {
			d := currentMajorStore(t)
			saveSplitReview(t, d, mode == "split pending")
			var priorShort, priorWork string
			for n := range 2 {
				out, err := newProducer(t, d, fakeEvents{}, nil, nil).Tick(d.ctx)
				if err != nil || len(out.Planned)+len(out.Existing) > 0 || postUpgradePlans(t, d) != 0 {
					t.Fatalf("replayed a missing plan: %+v %v", out, err)
				}
				short, work := storedPartitionAdvice(t, d)
				if n > 0 && (short != priorShort || work != priorWork) {
					t.Errorf("empty replay changed the recovered instructions: %q %q", short, work)
				}
				priorShort, priorWork = short, work
				checkSplitRecovery(t, short, work)
			}
		})
	}
}

func saveSplitReview(t *testing.T, d liveDB, split bool) {
	t.Helper()
	event, ok := VersionChangeOf(versionEventOf(keyEvent(19)))
	if !ok {
		t.Fatal("invalid version event")
	}
	in := postUpgradeInput{Change: event, Database: d.name, Fallback: []int64{99},
		Tables: baseInput().Tables[:1], LiveText: &ReindexSection{
			Section: Section{State: SectionUnknown}, InventoryComplete: true,
			ReviewTotal: 3, Review: []TextReview{
				{Name: "public.a_child", Kind: "materialized view"},
				{Name: "public.routed", Kind: "partition key"},
				{Name: "public.z_parent", Kind: "materialized view"},
			}}}
	in.Tables[0].NeedsRefresh = true
	next := buildPostUpgrade(in)
	old := postUpgradeDraft{Skipped: next.Skipped,
		Operator: []string{legacyScope, priorView, legacyKey, priorTable, otherNote}}
	if split {
		old.Operator = []string{legacyScope, legacyGap, priorTable, otherNote}
		next.Operator = []string{legacyScope, legacyGap, legacyKey, priorView,
			`Check "public.z_parent". ` + legacyView}
	}
	conn, err := d.pool.Acquire(d.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	for _, draft := range []postUpgradeDraft{old, next} {
		if err := recordUpgradeReview(d.ctx, conn, in, draft); err != nil {
			t.Fatal(err)
		}
	}
	const staged = `SELECT count(*) FROM sage.findings
        WHERE category='post_upgrade_review' AND status='open' AND recommended_sql=''
          AND detail#>>'{pending_review,detail,planned_steps}'='1'
          AND detail#>>'{pending_review,detail,work}' LIKE '%public.a_child%'
          AND detail#>>'{pending_review,detail,work}' LIKE '%public.routed%'
          AND detail->>'work' LIKE '%public.orders%'`
	if countRows(t, d, staged) != 1 {
		t.Fatal("missing previous and pending reviews before interruption")
	}
}

func checkSplitRecovery(t *testing.T, short, work string) {
	t.Helper()
	for _, keep := range []string{otherNote, priorTable, `Check "public.z_parent".`} {
		if strings.Count(work, keep) != 1 {
			t.Errorf("lost independent work %q: %q", keep, work)
		}
	}
	for _, msg := range []string{short, work} {
		requireCurrentRouting(t, msg)
		requireViewOrder(t, msg)
		generated := strings.ReplaceAll(msg, otherNote, "")
		if strings.Count(generated, `Check "public.a_child".`) != 1 ||
			strings.Count(generated, `Check "public.routed".`) != 1 ||
			strings.Contains(msg, legacyView) || !strings.Contains(msg, "incomplete") ||
			!strings.Contains(msg, "application-maintained") {
			t.Errorf("need one current comparison for each example: %q", msg)
		}
	}
}
