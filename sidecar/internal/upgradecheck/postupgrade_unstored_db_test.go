package upgradecheck

import (
	"fmt"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/changeplan"
)

// Model the exact interruption before any findings or plan are stored.
// The catalog is synthetic. The manual finding and its retries use real PostgreSQL.
func TestCutoverUnstoredBudget(t *testing.T) {
	for _, previous := range []bool{false, true} {
		t.Run(fmt.Sprint(previous), func(t *testing.T) {
			d := postUpgradeFixture(t)
			in := saturatedProposal(t)
			in.Database = d.name
			conn, err := d.pool.Acquire(d.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Release()
			if previous {
				draft := postUpgradeDraft{Operator: []string{"Verify the previous copy."}}
				if err := recordUpgradeReview(d.ctx, conn, in, draft); err != nil {
					t.Fatal(err)
				}
			}
			draft := buildPostUpgrade(in)
			if len(draft.Plan.Steps) != changeplan.MaxSteps ||
				draft.Plan.Steps[changeplan.MaxSteps-1].ActionType != ReindexAction {
				t.Fatalf("unexpected work at the step bound: %+v", draft.Plan.Steps)
			}
			if err := recordUpgradeReview(d.ctx, conn, in, draft); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				r, err := newProducer(t, d, fakeEvents{}, nil, nil).Tick(d.ctx)
				if err != nil || len(r.Planned) != 0 || postUpgradePlans(t, d) != 0 {
					t.Fatalf("unexpected proposal without an event: %+v %v", r, err)
				}
			}
			requireUnstoredNotice(t, d, previous)
		})
	}
}

func saturatedProposal(t *testing.T) postUpgradeInput {
	t.Helper()
	in := baseInput()
	for len(in.Tables) < changeplan.MaxSteps-1 {
		off := uint32(len(in.Tables))
		table := in.Tables[0]
		table.Name = fmt.Sprintf("public.extra_%d", off)
		table.OID, table.Node = 300+off, 400+off
		in.Tables = append(in.Tables, table)
	}
	ix := in.Reindex[0]
	ix.Index, ix.OID, ix.Node = "public.additional", 501, 502
	in.Reindex = append(in.Reindex, ix)
	re := &in.Brief.CollationReindex
	second := re.Items[0]
	second.Index = ix.Index
	re.Items = append(re.Items, second)
	re.Total++
	return in
}

func requireUnstoredNotice(t *testing.T, d liveDB, previous bool) {
	t.Helper()
	const read = `SELECT recommendation,detail->>'work',detail->>'planned_steps',
        detail ? 'pending_review',recommended_sql
        FROM sage.findings WHERE category='post_upgrade_review' AND status='open'`
	var advice, work, n, sql string
	var pending bool
	err := d.pool.QueryRow(d.ctx, read).Scan(&advice, &work, &n, &pending, &sql)
	if err != nil || n != "0" || sql != "" || pending ||
		!strings.Contains(work, "public.additional") ||
		previous && !strings.Contains(work, "Verify the previous copy.") {
		t.Fatalf("false or lost handoff %q %q %q %v %q err=%v", advice, work, n, pending, sql, err)
	}
	for _, unsafe := range []string{"REINDEX INDEX", "after the plan"} {
		if strings.Contains(advice+" "+work, unsafe) {
			t.Errorf("operator asked to follow an absent plan: %s, %s", advice, work)
		}
	}
}
