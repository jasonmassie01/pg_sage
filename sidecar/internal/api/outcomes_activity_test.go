package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/outcomes"
	"github.com/pg-sage/sidecar/internal/policy"
)

const activityURL = "/api/v1/outcomes?view=activity"

func activityGet(t *testing.T, h http.Handler, extra string, u *auth.User) outcomes.ActivityResult {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, activityURL+extra, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, withUser(req, u))
	var r outcomes.ActivityResult
	body := w.Body.String()
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &r) != nil ||
		strings.Contains(body, `"summary"`) || r.Rows == nil || r.Outstanding == nil ||
		r.Errors == nil || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("activity %s %d %v %s", extra, w.Code, w.Header(), body)
	}
	return r
}

func TestOutcomesActivityBoundaryAndAuthorization(t *testing.T) {
	src := &dbAuthzSource{}
	src.set(2, map[string]string{"orders": auth.RoleOperator})
	h := outcomesMux(offlineFleet("orders", "hidden"), src)
	user := dbOperator(2)
	for _, bad := range []string{"&view=activity", "&plan_id=1", "&evidence=x", "&verdict=pending",
		"&after=1", "&after=", "&after=2026-01-01T12:00:00Z&since=3h", "&since=1ms",
		"&since=2h&since=1h", "&limit=3&limit=1", "&database=orders&database=hidden",
		"&limit=-1", "&limit=10001", "&database=../x", "&unknown=1"} {
		if code, _, body := inboxGet(t, h, activityURL+bad, user); code != 400 {
			t.Errorf("ambiguous or invalid %q = %d %s", bad, code, body)
		}
	}
	if code, _, _ := inboxGet(t, h, activityURL, nil); code != http.StatusUnauthorized {
		t.Errorf("anonymous status %d", code)
	}
	if code, _, body := inboxGet(t, h, activityURL+"&database=hidden", user); code != 404 ||
		strings.Contains(body, "hidden") {
		t.Errorf("hidden database leaked: %d %s", code, body)
	}
	r := activityGet(t, h, "", user)
	if !r.Partial || r.Coverage.Read != 0 || r.Coverage.Requested != 1 || len(r.Errors) != 1 ||
		r.Errors[0].Database != "orders" || !strings.Contains(r.Errors[0].Error, "not connected") ||
		r.Since != "24h" || len(r.Outstanding) != 0 || len(r.Rows) != 0 {
		t.Fatalf("offline ledger treated as empty: %+v", r)
	}
	r = activityGet(t, outcomesMux(nil, nil), "", user)
	if !r.Partial || r.Coverage.Requested != 0 || r.Coverage.Read != 0 {
		t.Fatalf("no sources treated as complete: %+v", r)
	}
}

func activitySeed(t *testing.T, m *fleet.DatabaseManager, name string, at time.Time) {
	t.Helper()
	pool := planDB(t, "activity_api_"+name)
	cfg := config.DefaultConfig()
	cfg.Trust.Level = "advisory"
	ex := executor.New(pool, cfg, time.Now(), func(string, string, ...any) {})
	ex.EnableStandingPolicyDocument(policy.StaffedProfile(), nil)
	m.RegisterInstance(&fleet.DatabaseInstance{Name: name, Pool: pool, Executor: ex,
		Config: config.DatabaseConfig{Name: name}, Status: &fleet.InstanceStatus{}})
	inboxExec(t, pool, `INSERT INTO sage.action_log (id, executed_at, action_type, finding_id,
		sql_executed, rollback_sql, outcome, approved_by, justification) VALUES
		(9007199254740993,$1,'create_index',9007199254740995,
		 'CREATE INDEX secret_idx ON public.orders (id)', 'DROP INDEX CONCURRENTLY public.secret_idx',
		 'monitoring',22,repeat('xyz', 5000)) RETURNING id`, at.Add(-2*time.Hour))
	inboxExec(t, pool, `INSERT INTO sage.action_outcome (action_log_id, action_class,
		predicted, prediction_method, verdict, observed, decided_at)
		VALUES (9007199254740993,'index_create','{}','none','regressed','{}',$1)
		RETURNING action_log_id`, at)
}

func TestOutcomesActivityScopedTiesAndAccounting(t *testing.T) {
	m := fleet.NewManager(config.DefaultConfig())
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	activitySeed(t, m, "orders", at)
	activitySeed(t, m, "billing", at)
	h := outcomesMux(m, nil)
	v := testViewerUser()
	since := "&after=" + at.Add(-time.Microsecond).Format(time.RFC3339Nano)
	r := activityGet(t, h, since, v)
	if r.Partial || r.Coverage.Requested != 2 || r.Coverage.Read != 2 || len(r.Rows) != 2 ||
		len(r.Outstanding) != 2 || r.Rows[0].Database != "billing" ||
		r.Rows[1].Database != "orders" || r.Outstanding[0].Database != "billing" ||
		r.Rows[0].ActionIDText != "9007199254740993" || r.Rows[0].FindingIDText != "9007199254740995" ||
		r.Rows[0].RollbackCandidate || r.Outstanding[1].RollbackCandidate ||
		r.Rows[1].Origin != "approved" || len(r.Rows[0].Why) > 1024 {
		t.Fatalf("scope, precision or text limits: %+v", r)
	}
	raw, err := json.Marshal(r)
	if err != nil || strings.Contains(string(raw), "secret_idx") {
		t.Fatalf("raw SQL leaked, marshal err %v", err)
	}
	r = activityGet(t, h, since+"&limit=1", v)
	if !r.Partial || !r.Truncated || !r.OutstandingTruncated ||
		len(r.Rows) != 1 || len(r.Outstanding) != 1 || r.Rows[0].Database != "billing" {
		t.Fatalf("global truncation hidden: %+v", r)
	}
	r = activityGet(t, h, "&database=orders&after="+at.Format(time.RFC3339Nano), v)
	if len(r.Rows) != 0 || r.Partial || len(r.Outstanding) != 1 ||
		r.Outstanding[0].Database != "orders" || r.Coverage.Requested != 1 {
		t.Fatalf("exact cursor or database ignored: %+v", r)
	}
	code, _, body := inboxGet(t, h, "/api/v1/outcomes?since=2h", v)
	if code != 200 || !strings.Contains(body, `"changes":0`) ||
		strings.Contains(body, "outstanding") || strings.Contains(body, "action_id_text") {
		t.Fatalf("old execution ledger changed %d %s", code, body)
	}
}

func TestOutcomesActivityObservationAndDisabled(t *testing.T) {
	m := fleet.NewManager(config.DefaultConfig())
	activitySeed(t, m, "orders", time.Now().UTC().Add(-time.Hour))
	ex := m.GetInstance("orders").Executor
	h := outcomesMux(m, nil)
	check := func(want bool) {
		t.Helper()
		r := activityGet(t, h, "", dbOperator(2))
		if len(r.Rows) != 1 || r.Rows[0].RollbackCandidate != want ||
			len(r.Outstanding) != 1 || r.Outstanding[0].RollbackCandidate != want {
			t.Fatalf("expected candidate=%v: %+v", want, r)
		}
	}
	check(true)
	ex.SetExecutorEnabled(false)
	check(false)
	ex.SetExecutorEnabled(true)
	if err := ex.SetTrustLevel("observation"); err != nil {
		t.Fatal(err)
	}
	check(false)
	if err := ex.SetTrustLevel("advisory"); err != nil {
		t.Fatal(err)
	}
	check(true)
	if n, err := m.EmergencyStopStrict("orders", "test"); err != nil || n != 1 {
		t.Fatalf("emergency stop changed %d, err %v", n, err)
	}
	check(false)
}

func TestOutcomesActivityExactIdentityAfterRecovery(t *testing.T) {
	m := fleet.NewManager(config.DefaultConfig())
	activitySeed(t, m, "orders", time.Now().UTC().Add(-time.Hour))
	inst := m.GetInstance("orders")
	inboxExec(t, inst.Pool, `UPDATE sage.action_log SET outcome='rolled_back', measured_at=now()
		WHERE id=9007199254740993 RETURNING id`)
	h := outcomesMux(m, nil)
	r := activityGet(t, h, "&database=orders&since=10m", dbOperator(2))
	if r.Partial || len(r.Rows) != 1 || len(r.Outstanding) != 0 ||
		r.Rows[0].RollbackState != "rolled_back" || r.Rows[0].RollbackCandidate ||
		r.Rows[0].ActionIDText != "9007199254740993" || r.Rows[0].RecoveredAt == nil ||
		r.Rows[0].ActivityKind != "recovery" {
		t.Fatalf("reversed action still offers Undo: %+v", r)
	}
	code, _, body := inboxGet(t, h, "/api/v1/outcomes?database=orders", dbOperator(2))
	if code != 200 || !strings.Contains(body, `"action_id":9007199254740993`) ||
		strings.Contains(body, "rollback_candidate") || strings.Contains(body, "action_id_text") {
		t.Fatalf("default wire now exposes activity affordances: %d %s", code, body)
	}
}

func TestOutcomesActivityCapabilitiesAndReadFailure(t *testing.T) {
	m := fleet.NewManager(config.DefaultConfig())
	at := time.Now().UTC().Add(-time.Hour)
	activitySeed(t, m, "orders", at)
	activitySeed(t, m, "billing", at)
	src := &dbAuthzSource{}
	src.set(2, map[string]string{"orders": auth.RoleViewer, "billing": auth.RoleOperator})
	h := outcomesMux(m, src)
	r := activityGet(t, h, "", dbOperator(2))
	if len(r.Rows) != 2 || len(r.Outstanding) != 2 || !r.Rows[0].RollbackCandidate ||
		r.Rows[1].RollbackCandidate || !r.Outstanding[0].RollbackCandidate ||
		r.Outstanding[1].RollbackCandidate {
		t.Fatalf("per-database role ignored: %+v", r)
	}
	m.SetObserveOnly([]string{"billing"})
	r = activityGet(t, h, "&database=billing", dbOperator(2))
	if len(r.Rows) != 1 || r.Rows[0].RollbackCandidate || r.Outstanding[0].RollbackCandidate {
		t.Fatalf("observe-only member got an Undo affordance: %+v", r)
	}
	pool := m.GetInstance("orders").Pool
	_, err := pool.Exec(context.Background(), "ALTER TABLE sage.action_log RENAME TO gone")
	if err != nil {
		t.Fatal(err)
	}
	r = activityGet(t, h, "", dbOperator(2))
	if len(r.Rows) != 1 || r.Rows[0].Database != "billing" || r.Coverage.Read != 1 ||
		r.Coverage.Requested != 2 || !r.Partial || len(r.Errors) != 1 ||
		r.Errors[0].Database != "orders" || strings.Contains(r.Errors[0].Error, "sage.") ||
		strings.Contains(r.Errors[0].Error, "SQLSTATE") {
		t.Fatalf("failed database hid the healthy one or leaked SQL detail: %+v", r)
	}
}
