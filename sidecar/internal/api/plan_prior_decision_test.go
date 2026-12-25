package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/changeplan"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
)

// The same hash can have a new independent approval after a browser read.
// Both operations take the plan lock. Interleave them in a known order here.
func TestPriorDecisionsAtSamePlanHash(t *testing.T) {
	pool := planDB(t, "prior_decision")
	p := twoStepPlan(t, pool, "decide with another person")
	mgr := fleet.NewManager(config.DefaultConfig())
	mgr.RegisterInstance(&fleet.DatabaseInstance{Name: "orders", Pool: pool,
		Status: &fleet.InstanceStatus{}})
	op := planRouter(t, mgr, testOperatorUser())
	base := fmt.Sprintf("/api/v1/plans/%d", p.ID)
	s := changeplan.NewStore(pool)
	if a, err := s.ApproveStep(t.Context(), p.ID, p.Steps[1].ID, p.PlanHash, 63,
		changeplan.ViaCLI); err != nil || a.ID <= 0 {
		t.Fatalf("making a separate decision: %d %v", a.ID, err)
	}
	send := reviewedPlanRequest(t, op, base, p.PlanHash)
	send(400, "invalid_request", "")
	send(400, "invalid_request", "none", "2")
	send(409, "approvals_changed", "none")
	send(409, "approvals_changed", "1")
	if got := planStatus(t, pool, p.ID); got != "proposed" {
		t.Fatalf("unreviewed approval set released work: %s", got)
	}
	send(200, "approved", "2")
	cov := planCoverage(t, op, base)
	if len(cov) != 2 || cov[0]["covered"] != false || cov[1]["by"] != "step" {
		t.Fatalf("independent decision lost: %+v", cov)
	}
	send(409, "not_pending", "2")
	if approvals, err := s.Approvals(t.Context(), p.ID); err != nil || len(approvals) != 1 ||
		approvals[0].Mode != changeplan.ModeStep {
		t.Fatalf("unexpected decisions: %+v (%v)", approvals, err)
	}
	// Clients intentionally replacing an approved decision still have that operation.
	body := fmt.Sprintf(`{"plan_hash":%q,"mode":"all"}`, p.PlanHash)
	code, _, reply := planCall(t, op, http.MethodPost, base+"/approve", body, "")
	if code != 200 || planCoverage(t, op, base)[0]["covered"] != true {
		t.Fatalf("explicit mode replacement lost: %d %s", code, reply)
	}
}

func reviewedPlanRequest(t *testing.T, op http.Handler, base, hash string) func(int, string,
	...string) {
	t.Helper()
	return func(want int, marker string, values ...string) {
		t.Helper()
		body := fmt.Sprintf(`{"plan_hash":%q,"mode":"step"}`, hash)
		req := httptest.NewRequest(http.MethodPost, base+"/approve", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for _, value := range values {
			req.Header.Add("X-Pg-Sage-Reviewed-Steps", value)
		}
		out := httptest.NewRecorder()
		op.ServeHTTP(out, req)
		if out.Code != want || !strings.Contains(out.Body.String(), marker) {
			t.Errorf("reviewed %v: got %d %s, want %d %s", values, out.Code, out.Body, want, marker)
		}
	}
}

func TestPriorDecisionsOnEmptyProposal(t *testing.T) {
	pool := planDB(t, "prior_empty")
	p := twoStepPlan(t, pool, "check a plan without independent approvals")
	mgr := fleet.NewManager(config.DefaultConfig())
	mgr.RegisterInstance(&fleet.DatabaseInstance{Name: "orders", Pool: pool,
		Status: &fleet.InstanceStatus{}})
	op := planRouter(t, mgr, testOperatorUser())
	base := fmt.Sprintf("/api/v1/plans/%d", p.ID)
	send := reviewedPlanRequest(t, op, base, p.PlanHash)
	send(409, "approvals_changed", "1,2")
	send(200, "approved", "none")
	cov := planCoverage(t, op, base)
	if len(cov) != 2 || cov[0]["covered"] != false || cov[1]["covered"] != false {
		t.Fatalf("unexpected step grant: %+v", cov)
	}
}
