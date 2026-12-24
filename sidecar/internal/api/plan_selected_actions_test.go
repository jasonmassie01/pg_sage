package api

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
)

// Through the live router, including the plan lock and database scope.
// Concurrent decisions and changed permissions have engine tests.
func TestSelectedActionsRoundTrip(t *testing.T) {
	pool := planDB(t, "bounded_action_list")
	p := twoStepPlan(t, pool, "select the later action")
	mgr := fleet.NewManager(config.DefaultConfig())
	mgr.RegisterInstance(&fleet.DatabaseInstance{Name: "orders", Pool: pool,
		Status: &fleet.InstanceStatus{}})
	op := planRouter(t, mgr, testOperatorUser())
	base := fmt.Sprintf("/api/v1/plans/%d", p.ID)
	approve := func(actions string) (int, string) {
		t.Helper()
		req := fmt.Sprintf(`{"plan_hash":%q,"mode":"step","action_ordinals":%s}`,
			p.PlanHash, actions)
		code, _, body := planCall(t, op, http.MethodPost, base+"/approve", req, "")
		return code, body
	}
	for _, raw := range []string{`"all"`, "[1.2]", "[0]", "[]", "[2,2]", "[3]"} {
		if code, body := approve(raw); code != 400 || planStatus(t, pool, p.ID) != "proposed" {
			t.Errorf("payload %s not rejected cleanly: %d %s", raw, code, body)
		}
	}
	if code, body := approve("[2]"); code != 200 {
		t.Fatalf("bounded decision refused: %d %s", code, body)
	}
	cov := planCoverage(t, op, base)
	if len(cov) != 2 || cov[0]["covered"] != false || cov[1]["covered"] != true ||
		cov[1]["by"] != "plan" {
		t.Fatalf("selected step lost: %v", cov)
	}
	if code, body := approve("null"); code != 200 {
		t.Fatalf("step decision not restored: %d %s", code, body)
	}
	cov = planCoverage(t, op, base)
	if len(cov) != 2 || cov[0]["covered"] != false || cov[1]["covered"] != false {
		t.Fatalf("step-only decision leaked scope: %v", cov)
	}
}
