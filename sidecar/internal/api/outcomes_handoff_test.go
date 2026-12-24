package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
)

const stageAction = "9007199254740993"
const stagePlan = "9223372036854775807"
const stageEvidence = "schema/table/public.orders + review"

func stageURL(action, plan, evidence string) string {
	params := url.Values{"action_id": {action}, "database": {"orders"},
		"plan_id": {plan}, "evidence": {evidence}}
	return "/api/v1/outcomes?" + params.Encode()
}

func stageFixture(t *testing.T) (*fleet.DatabaseManager, http.Handler) {
	t.Helper()
	mgr := fleet.NewManager(config.DefaultConfig())
	p := planDB(t, "ledger_handoff")
	mgr.RegisterInstance(&fleet.DatabaseInstance{Name: "orders", Pool: p,
		Config: config.DatabaseConfig{Name: "orders"}, Status: &fleet.InstanceStatus{}})
	plan := inboxExec(t, p, `INSERT INTO sage.plan (id,goal,origin,status,plan_hash,created_by)
		VALUES (9223372036854775807,'orders','person','running',repeat('a',64),'ops')
		RETURNING id`)
	for i, action := range []int64{9007199254740993, 9007199254740992} {
		inboxExec(t, p, `INSERT INTO sage.action_log
			(id,executed_at,action_type,sql_executed,outcome,rollback_sql)
			VALUES ($1,now()-interval '410 days','create_index','index','success','drop')
			RETURNING id`, action)
		inboxExec(t, p, `INSERT INTO sage.plan_step
			(plan_id,ordinal,kind,metric,expected_direction,expected_source,deadline_minutes,
			 on_improved,on_no_change,on_regressed,on_inconclusive,on_expired,action_log_id,
			 evidence_ids,state)
			VALUES ($1,$2,'action','blocks_per_call','down','hypopg',60,'keep','keep',
			 'revert_step','halt_ask','halt_ask',$3,ARRAY[$4::text],'executed') RETURNING id`,
			plan, i+1, action, stageEvidence)
		inboxExec(t, p, `INSERT INTO sage.decision
			(feature,intent,verdict,risk_tier,reason,evidence_id,action_log_id)
			VALUES ('index','create_index','queue_approval','moderate','policy',$2,$1)
			RETURNING id`, action, []string{"decision-only", "other-decision"}[i])
	}
	return mgr, outcomesMux(mgr, nil)
}

func TestLedgerHandoffExactStage(t *testing.T) {
	_, h := stageFixture(t)
	path := stageURL(stageAction, stagePlan, stageEvidence)
	code, _, body := inboxGet(t, h, path, testViewerUser())
	var answer struct {
		Rows []struct {
			Action   string `json:"action_id_text"`
			Plan     string `json:"plan_id_text"`
			Match    string `json:"matched_evidence_id"`
			Decision string `json:"evidence_id"`
			Database string `json:"database"`
		} `json:"rows"`
		Summary struct {
			Changes int `json:"changes"`
		} `json:"summary"`
	}
	if code != 200 || json.Unmarshal([]byte(body), &answer) != nil || len(answer.Rows) != 1 ||
		answer.Summary.Changes != 1 {
		t.Fatalf("one exact old stage required, got %d %s", code, body)
	}
	r := answer.Rows[0]
	if r.Action != stageAction || r.Plan != stagePlan || r.Match != stageEvidence ||
		r.Decision != "decision-only" || r.Database != "orders" {
		t.Fatalf("wrong identity: %+v", r)
	}
	// Both stages use this evidence. An unrelated ID or the decision's own
	// evidence is not proof that this stage cited it.
	for _, bad := range []string{
		stageURL("1", stagePlan, stageEvidence),
		stageURL(stageAction, "1", stageEvidence),
		stageURL(stageAction, stagePlan, "decision-only"),
		stageURL(stageAction, stagePlan, "unrelated"),
	} {
		code, _, body = inboxGet(t, h, bad, testViewerUser())
		if code != 200 || !strings.Contains(body, `"rows":[]`) ||
			!strings.Contains(body, `"changes":0`) {
			t.Errorf("nonmatching stage returned data for %s: %d %s", bad, code, body)
		}
	}
}

func TestLedgerHandoffNoBroadFallback(t *testing.T) {
	h := outcomesMux(offlineFleet("orders", "private"), nil)
	prefix := "/api/v1/outcomes?"
	valid := "database=orders&plan_id=2&action_id=3&evidence=e"
	for _, query := range []string{
		"action_id=3", "action=3&plan=2", "database=orders&action_id=3&evidence=e",
		"action_id=3&plan_id=2&evidence=e", "database=all&action_id=3&plan_id=2&evidence=e",
		"database=orders&action_id=3&plan_id=2", "database=orders&action_id=3&plan_id=2&evidence=",
		"database=orders&action_id=3&plan_id=2&evidence=%20",
		"database=orders&action_id=3&plan_id=2&evidence=%zz",
		"database=orders&action_id=0&plan_id=2&evidence=e",
		"database=orders&action_id=%2B3&plan_id=2&evidence=e",
		"database=orders&action_id=3&plan_id=02&evidence=e",
		"database=orders&action_id=9223372036854775808&plan_id=2&evidence=e",
		valid + "&action_id=3", valid + "&database=orders", valid + "&plan_id=3",
		valid + "&evidence=e", valid + "&since=24h", valid + "&view=activity",
		valid + "&db=private", valid + "&action=3", valid + "&plan=2",
		"evidence=e&evidence=other", "evidence=e&database=orders&database=private",
	} {
		code, _, body := inboxGet(t, h, prefix+query, testViewerUser())
		if code != http.StatusBadRequest || strings.Contains(body, "private") {
			t.Errorf("ambiguous request %s: %d, want safe 400", query, code)
		}
	}
	src := &dbAuthzSource{}
	src.set(2, map[string]string{"orders": auth.RoleOperator})
	h = outcomesMux(offlineFleet("orders", "private"), src)
	path := strings.Replace(prefix+valid, "orders", "private", 1)
	if code, _, body := inboxGet(t, h, path, dbOperator(2)); code != 404 ||
		strings.Contains(body, "private") {
		t.Fatalf("hidden target disclosed: %d %s", code, body)
	}
}

func TestLedgerHandoffNoStoredReply(t *testing.T) {
	h := outcomesMux(offlineFleet("orders"), nil)
	for _, path := range []string{stageURL("1", "2", "e"),
		"/api/v1/outcomes?database=orders&evidence=e", "/api/v1/outcomes?database=orders"} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		h.ServeHTTP(w, withUser(r, testViewerUser()))
		if w.Code != 200 || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") ||
			!strings.Contains(w.Body.String(), "not connected") {
			t.Errorf("missing no-store or missing read error: %s %v", path, w.Header())
		}
	}
}

func TestLedgerHandoffReversalAndAmbiguity(t *testing.T) {
	mgr, h := stageFixture(t)
	p := mgr.GetInstance("orders").Pool
	id, _ := strconv.ParseInt(stageAction, 10, 64)
	inboxExec(t, p, `INSERT INTO sage.action_outcome
		(action_log_id,action_class,predicted,prediction_method,verdict,observed)
		VALUES ($1,'index_create','{}','none','improved',
		  '{"metric":"blocks_per_call","before":10,"after":1}') RETURNING action_log_id`, id)
	inboxExec(t, p, `UPDATE sage.plan_step SET state='reverted',verdict='regressed'
		WHERE action_log_id=$1 RETURNING id`, id)
	path := stageURL(stageAction, stagePlan, stageEvidence)
	code, _, body := inboxGet(t, h, path, testViewerUser())
	if code != 200 || !strings.Contains(body, `"verdict":"regressed"`) ||
		!strings.Contains(body, `"measured":null`) ||
		!strings.Contains(body, `"rollback_state":"rolling_back"`) {
		t.Errorf("unconfirmed reversal must retain the adverse verdict: %d %s", code, body)
	}
	inboxExec(t, p, `INSERT INTO sage.plan_event(plan_id,step_id,kind,actor,plan_hash,detail)
		SELECT plan_id,id,'step_reverted','engine',repeat('a',64),'{"to":"reverted"}'
		FROM sage.plan_step WHERE action_log_id=$1 RETURNING id`, id)
	code, _, body = inboxGet(t, h, path, testViewerUser())
	if code != 200 || !strings.Contains(body, `"rollback_state":"rolled_back"`) ||
		!strings.Contains(body, `"reverted":1`) {
		t.Errorf("confirmed reversal missing: %d %s", code, body)
	}
	inboxExec(t, p, `UPDATE sage.plan_step SET action_log_id=$1 WHERE ordinal=2 RETURNING id`, id)
	code, _, body = inboxGet(t, h, path, testViewerUser())
	if code != 200 || !strings.Contains(body, `"rows":[]`) {
		t.Errorf("ambiguous linkage must not pick a step: %d %s", code, body)
	}
}
