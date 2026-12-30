package upgradecheck

import (
	"fmt"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/sre/changefeed"
)

// Separate the preview from the persisted list. A server can have both a
// collation discrepancy and a table with no observed verification workload.
// Existing mixed tests cover cancellation and unsuccessful proposal storage.
func TestCutoverVisibleRemainingTable(t *testing.T) {
	d := postUpgradeFixture(t)
	d.exec(t, "DROP INDEX public.notes_a",
		"CREATE TABLE public.untracked WITH (autovacuum_enabled=false) AS SELECT 1 AS k")
	ev := fakeEvents{events: []changefeed.Event{versionEventOf(d.upgradeEventID())}}
	for i := range 2 {
		out, err := newProducer(t, d, ev, nil, nil).Tick(d.ctx)
		if err != nil || len(out.Planned)+len(out.Existing) != 1 || postUpgradePlans(t, d) != 1 {
			t.Fatalf("proposal count on discovery %d: %+v %v", i, out, err)
		}
		const q = `SELECT recommendation, detail->'work', (detail->>'planned_steps')::int
            FROM sage.findings WHERE category='post_upgrade_review' AND status='open'
              AND detail->>'change'=$1 AND detail->>'operator_only'='true'
              AND recommended_sql='' AND occurrence_count=1`
		var short string
		var work []string
		var steps int
		err = d.pool.QueryRow(d.ctx, q, d.upgradeEventID()).Scan(&short, &work, &steps)
		if err != nil || steps != 2 || len(work) == 0 {
			t.Fatalf("missing receipt %d: %+v %v", steps, work, err)
		}
		requireVisibleTable(t, d.major, short, strings.Join(work, " "))
	}
	requireAnalyzeCount(t, d, "public.untracked", 0)
}

func requireVisibleTable(t *testing.T, major int, short, full string) {
	t.Helper()
	need := []string{"public.untracked", "no target queries"}
	if major >= 18 {
		need = append(need, "--no-statistics")
	}
	if major == 19 {
		need = append(need, textScope, "text inventory")
		if !strings.Contains(full, "en-US-x-icu") {
			t.Errorf("missing live version evidence: %s", full)
		}
	}
	for _, term := range need {
		if !strings.Contains(short, term) || !strings.Contains(full, term) {
			t.Errorf("lost %q, preview %q, full %q", term, short, full)
		}
	}
	if strings.Contains(full, "public.notes") || strings.Contains(full, "public.orders") {
		t.Errorf("included work already in the proposal: %s", full)
	}
}

// Pure catalog and preview boundary. The producer and storage path is above.
func TestCutoverFirstTableAcrossCap(t *testing.T) {
	for _, n := range []int{maxLiveTables, maxLiveTables + 1} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			t.Parallel()
			in := visibleCatalog(n)
			out := buildPostUpgrade(in)
			lines := append(out.Skipped, out.Operator...)
			short, full := reviewAdvice(lines), strings.Join(lines, " ")
			if len(out.Plan.Steps) != 1 || out.Plan.Steps[0].ProposedSQL != "ANALYZE public.orders" {
				t.Fatalf("unexpected proposal: %+v", out.Plan.Steps)
			}
			if !strings.Contains(short, "public.untracked") ||
				!strings.Contains(short, "no target queries") || !strings.Contains(short, textScope) ||
				!strings.Contains(short, "--no-statistics") {
				t.Errorf("missing table or reminder: %s", short)
			}
			if !strings.Contains(short, "public.after") || strings.Contains(short, "public.before") ||
				strings.Count(full, "public.before") != 1 || strings.Count(full, "public.after") != 1 {
				t.Errorf("outdated comparison: %q in %q", short, full)
			}
			if strings.Contains(full, "remaining schemas") != (n > maxLiveTables) ||
				strings.Contains(short, "1 more items") || !strings.Contains(short, "more items") {
				t.Errorf("missing or incorrect count: %s, %s", short, full)
			}
		})
	}
}

func visibleCatalog(n int) postUpgradeInput {
	in := baseInput()
	in.Change.Old, in.Change.New = 180007, 190000
	in.Brief.Source.Major, in.Brief.Target.Major = 18, 19
	in.Fallback, in.Reindex = nil, nil
	planned, manual := in.Tables[1], in.Tables[0]
	manual.Name = "public.untracked"
	planned.NeedsRefresh, manual.NeedsRefresh = true, true
	in.Tables = make([]LiveTable, n)
	in.Tables[0], in.Tables[1] = planned, manual
	for i := 2; i < n; i++ {
		in.Tables[i] = LiveTable{OID: uint32(i + 500), Node: uint32(i + 600), DatabaseOID: 17,
			Name: fmt.Sprintf("public.stable%d", i), CanMaintain: true}
	}
	in.Brief.CollationReindex = ReindexSection{Section: Section{State: SectionUnknown},
		InventoryComplete: true, ReviewTotal: 1,
		Review: []TextReview{{Name: "public.before", Kind: "partition key"}}}
	live := in.Brief.CollationReindex
	live.Review = []TextReview{{Name: "public.after", Kind: "partition key"}}
	in.LiveText = &live
	return in
}
