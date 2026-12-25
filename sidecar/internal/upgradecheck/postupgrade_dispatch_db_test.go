package upgradecheck

import (
	"context"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/changeplan"
)

// This seam only changes the test database between queue claim and the
// real executor. Both the persisted approval and the actual SQL are live.
type dispatchProbe struct {
	manual     changeplan.ManualExecutor
	afterClaim func()
}

func (p dispatchProbe) ExecuteManual(ctx context.Context, id int, sql, inverse string,
	person *int) (int64, error) {
	if p.afterClaim != nil {
		p.afterClaim()
	}
	return p.manual.ExecuteManual(ctx, id, sql, inverse, person)
}

func TestPostUpgradeDB_AdmissionStaysCurrentUntilDispatch(t *testing.T) {
	for name, change := range map[string]string{
		"expired claim": `UPDATE sage.plan_step SET claimed_until=clock_timestamp()-interval '1 s'
			WHERE state='running'`,
		"expired queue": `UPDATE sage.action_queue SET expires_at=clock_timestamp()-interval '1 s'
			WHERE status='approved'`,
		"revised goal": `UPDATE sage.plan SET goal='new unreviewed goal' WHERE status='running'`,
	} {
		t.Run(name, func(t *testing.T) {
			d := postUpgradeFixture(t)
			intercepted := 0
			u := interceptedUpgrade(t, d, func() {
				tag, err := d.pool.Exec(d.ctx, change)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("test change: %v %v", tag, err)
				}
				intercepted++
			})
			p := proposeUpgrade(t, d, u)
			if _, err := u.store.Approve(d.ctx, p.ID, p.PlanHash, 7); err != nil {
				t.Fatal(err)
			}
			u.ticks(t, 2)
			r := u.plan(t, p.ID).Steps[0].Runtime
			if intercepted != 1 || r.ActionLogID != nil || r.ExecutedAt != nil ||
				r.State != changeplan.StateFailed || strings.TrimSpace(r.StateReason) == "" {
				t.Fatalf("must withhold before execution: %d %+v", intercepted, r)
			}
			if n := countRows(t, d, "SELECT count(*) FROM sage.execution_attempt"); n != 0 {
				t.Fatalf("%d attempts recorded after lost authority", n)
			}
			requireAnalyzeCount(t, d, "public.notes", 0)
			requireAnalyzeCount(t, d, "public.orders", 0)
		})
	}
}

func TestPostUpgradeBuild_InvalidPhysicalScopesAreRejected(t *testing.T) {
	for _, bad := range []string{"missing", "duplicate", "cross-database", "retyped", "unbound",
		"ordinal", "invalid"} {
		p := withFindings(buildPostUpgrade(baseInput()).Plan)
		targets := p.Scope.UpgradeTargets
		switch bad {
		case "missing":
			p.Scope.UpgradeTargets = targets[:1]
		case "duplicate":
			targets[1] = targets[0]
		case "cross-database":
			targets[0].Database++
		case "retyped":
			p.Origin = changeplan.OriginPerson
		case "unbound":
			p.Steps[0].FindingID = nil
		case "ordinal":
			p.Steps[0].Ordinal = 99
		case "invalid":
			targets[1].Node = 0
		}
		for i := range p.Steps {
			p.Steps[i] = p.Steps[i].WithDefaults()
		}
		problems, err := changeplan.Validate(t.Context(), p, allResolver{})
		if err != nil || len(problems) == 0 {
			t.Fatalf("missing refusal for %s: %v %v", bad, problems, err)
		}
		found := false
		for _, problem := range problems {
			if problem.Code == changeplan.CodeEvidenceUnresolved {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s had no unresolved evidence: %v", bad, problems)
		}
	}
}
