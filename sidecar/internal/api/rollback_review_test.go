package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/policy"
)

const reviewedPath = detailScopeURL + "/rollback?database=orders"
const reviewedReason = `{"record_kind":"executed","reason":"writes slowed"}`

type undoExample struct {
	inst *fleet.DatabaseInstance
	mgr  *fleet.DatabaseManager
	mux  *http.ServeMux
}

func undoTarget(t *testing.T) *fleet.DatabaseInstance {
	t.Helper()
	p := addScopedAction(t, "reviewed", "ANALYZE public.rollback_review_probe")
	if _, err := p.Exec(t.Context(), `CREATE TABLE public.rollback_review_probe (a int)`); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Trust: config.TrustConfig{Level: "advisory"}}
	e := executor.New(p, cfg, time.Now(), func(string, string, ...any) {})
	e.EnableStandingPolicyDocument(policy.UnattendedProfile(), nil)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := e.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	return &fleet.DatabaseInstance{Name: "orders", Pool: p, DatabaseID: 17, Executor: e}
}

func undoFixture(t *testing.T) undoExample {
	t.Helper()
	f := undoExample{undoTarget(t), fleet.NewManager(config.DefaultConfig()), http.NewServeMux()}
	f.mgr.RegisterInstance(f.inst)
	registerObservabilityRoutes(f.mux, f.mgr, nil)
	registerFleetActionRoutes(f.mux, &ActionDeps{Fleet: f.mgr})
	return f
}

func (f undoExample) tag(t *testing.T, user *auth.User) string {
	t.Helper()
	code, action, _ := inboxGet(t, f.mux, detailScopeURL+"?database=orders", user)
	key, ok := action["rollback_review"].(string)
	if code != 200 || !ok || len(key) != 64 || action["id"] != detailScopeID {
		t.Fatalf("action %d, id %v, review length %d", code, action["id"], len(key))
	}
	return `"` + key + `"`
}

func (f undoExample) post(user *auth.User, url, body string,
	tags ...string,
) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Sage-Surface", "inbox")
	for _, tag := range tags {
		req.Header.Add("If-Match", tag)
	}
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, withUser(req, user))
	return w
}

func (f undoExample) outcome(t *testing.T, want, reason string) {
	t.Helper()
	var got, why string
	err := f.inst.Pool.QueryRow(t.Context(),
		`SELECT outcome, COALESCE(rollback_reason,'') FROM sage.action_log WHERE id = $1`,
		detailScopeID).Scan(&got, &why)
	if err != nil || got != want || why != reason {
		t.Errorf("outcome %s reason %q, want %s %q (%v)", got, why, want, reason, err)
	}
}

func TestReviewedRollbackListAndDetailAgree(t *testing.T) {
	f := undoFixture(t)
	u := testAdminUser()
	key := f.tag(t, u)
	code, ledger, _ := inboxGet(t, f.mux, "/api/v1/actions?database=orders", u)
	rows, ok := ledger["actions"].([]any)
	if code != 200 || !ok || len(rows) != 1 {
		t.Fatalf("status %d, ledger rows %d", code, len(rows))
	}
	row, ok := rows[0].(map[string]any)
	if !ok || row["rollback_review"] != strings.Trim(key, `"`) || row["id"] != detailScopeID {
		t.Fatal("history and detail disagree about the execution")
	}
	if key == f.tag(t, dbOperator(2)) {
		t.Fatal("another operator inherited the review")
	}
	w := f.post(u, reviewedPath, reviewedReason, key)
	var body map[string]any
	err := json.Unmarshal(w.Body.Bytes(), &body)
	if w.Code != 200 || err != nil || body["status"] != "rolled_back" ||
		body["action_id"] != detailScopeID || body["database"] != "orders" || body["ok"] != true {
		t.Fatalf("POST %d, response %s, decode %v", w.Code, w.Body.String(), err)
	}
	f.outcome(t, "rolled_back", "writes slowed")
	if w := f.post(u, reviewedPath, reviewedReason, key); w.Code != 412 {
		t.Errorf("stale replay status %d", w.Code)
	}
	f.outcome(t, "rolled_back", "writes slowed")
}

func TestReviewedRollbackRequiresOneExactExecution(t *testing.T) {
	f := undoFixture(t)
	u := testAdminUser()
	key := `"` + strings.Repeat("b", 64) + `"`
	for _, tc := range []struct {
		name, url, body string
		headers         []string
		code            int
	}{
		{"omitted", reviewedPath, reviewedReason, nil, 428},
		{"empty", reviewedPath, reviewedReason, []string{""}, 400},
		{"weak", reviewedPath, reviewedReason, []string{"W/" + key}, 400},
		{"wildcard", reviewedPath, reviewedReason, []string{"*"}, 400},
		{"duplicate", reviewedPath, reviewedReason, []string{key, key}, 400},
		{"duplicate db", reviewedPath + "&database=orders", reviewedReason, []string{key}, 400},
		{"invalid escape", reviewedPath + "&database=%ZZ", reviewedReason, []string{key}, 400},
		{"stale", reviewedPath, reviewedReason, []string{key}, 412},
		{"missing kind", reviewedPath, `{"reason":"verify"}`, []string{key}, 400},
		{"blank", reviewedPath, `{"record_kind":"executed","reason":"  "}`, []string{key}, 400},
		{"trailing", reviewedPath, reviewedReason + "{}", []string{key}, 400},
		{"wrong type", reviewedPath, `{"record_kind":42}`, []string{key}, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := f.post(u, tc.url, tc.body, tc.headers...)
			if w.Code != tc.code || strings.Contains(w.Body.String(), "rollback_review_probe") {
				t.Errorf("response %d, want %d without SQL", w.Code, tc.code)
			}
			f.outcome(t, "success", "")
		})
	}
}

func TestReviewedRollbackRefusesChangedTarget(t *testing.T) {
	f := undoFixture(t)
	u := testAdminUser()
	key := f.tag(t, u)
	for _, stmt := range []string{
		`UPDATE sage.action_log SET executed_at = executed_at + interval '1 microsecond'`,
		`UPDATE sage.action_log SET sql_executed = 'SELECT 2'`,
		`UPDATE sage.action_log SET rollback_sql = 'ANALYZE public.another_target'`,
		`UPDATE sage.action_log SET rollback_sql = 'ANALYZE public.rollback_review_probe'`,
	} {
		if _, err := f.inst.Pool.Exec(t.Context(), stmt); err != nil {
			t.Fatal(err)
		}
		w := f.post(u, reviewedPath, reviewedReason, key)
		if w.Code != 412 || !strings.Contains(w.Body.String(), "review") {
			t.Fatalf("stale target returned %d", w.Code)
		}
		f.outcome(t, "success", "")
		key = f.tag(t, u)
	}
}

func TestReviewedRollbackRejectsReusedRegistrationAndActor(t *testing.T) {
	f := undoFixture(t)
	u := testAdminUser()
	key := f.tag(t, u)
	if w := f.post(dbOperator(2), reviewedPath, reviewedReason, key); w.Code != 412 {
		t.Errorf("different actor returned %d", w.Code)
	}
	f.outcome(t, "success", "")
	replacement := undoTarget(t)
	replacement.RegisteredAt = f.inst.RegisteredAt
	f.mgr.RegisterInstance(replacement)
	f.inst = replacement
	if key == f.tag(t, u) {
		t.Fatal("replacement inherited a review")
	}
	if w := f.post(u, reviewedPath, reviewedReason, key); w.Code != 412 {
		t.Errorf("different registration returned %d", w.Code)
	}
	f.outcome(t, "success", "")
}

func TestReviewedRollbackPreviewFollowsExecutor(t *testing.T) {
	f := undoFixture(t)
	stmt := `UPDATE sage.action_log SET sql_executed=$1, rollback_sql=$2 WHERE id=$3`
	create := "CREATE INDEX CONCURRENTLY i ON public.orders(id)"
	for _, tc := range []struct {
		sql, preview, risk string
	}{
		{"DROP INDEX public.i", "DROP INDEX CONCURRENTLY public.i", "moderate"},
		{"DROP INDEX CONCURRENTLY public.i", "DROP INDEX CONCURRENTLY public.i", "moderate"},
	} {
		if _, err := f.inst.Pool.Exec(t.Context(), stmt, create, tc.sql, detailScopeID); err != nil {
			t.Fatal(err)
		}
		code, a, _ := inboxGet(t, f.mux, detailScopeURL+"?database=orders", testAdminUser())
		if code != 200 || a["rollback_sql"] != tc.sql || a["rollback_preview_sql"] != tc.preview ||
			a["rollback_risk"] != tc.risk || a["rollback_review"] == nil {
			t.Errorf("status %d preview %q risk %v", code, a["rollback_preview_sql"], a["rollback_risk"])
		}
	}
	legacy := "DELETE FROM hint_plan.hints WHERE query_id = 42 AND application_name = ''"
	for _, unknown := range []string{
		legacy, "DROP INDEX i", "DROP INDEX CONCURRENTLY i", "ANALYZE",
	} {
		if _, err := f.inst.Pool.Exec(t.Context(), stmt, create, unknown, detailScopeID); err != nil {
			t.Fatal(err)
		}
		code, a, _ := inboxGet(t, f.mux, detailScopeURL+"?database=orders", testAdminUser())
		if code != 200 || a["rollback_review"] != nil || a["rollback_unavailable"] == nil {
			t.Errorf("unclassified reversal unexpectedly offered %q", unknown)
		}
	}
}

func TestReviewedRollbackSingleDatabase(t *testing.T) {
	f := undoFixture(t)
	u := testAdminUser()
	tag := f.tag(t, u)
	f.mux = http.NewServeMux()
	registerExecutorActionRoutes(f.mux, &ActionDeps{Executor: f.inst.Executor}, f.mgr)
	w := f.post(u, reviewedPath, reviewedReason, tag)
	if w.Code != 200 || !strings.Contains(w.Body.String(), detailScopeID) {
		t.Fatalf("standalone rollback %d: %s", w.Code, w.Body.String())
	}
	f.outcome(t, "rolled_back", "writes slowed")
}

func TestReviewedRollbackNoLegacyFallback(t *testing.T) {
	f := undoFixture(t)
	u := testAdminUser()
	tag := f.tag(t, u)
	for _, tc := range []struct {
		name, url, body string
	}{
		{"duplicate", reviewedPath, `{"reason":"old","reason":"new","record_kind":"executed"}`},
		{"oversize", reviewedPath,
			`{"record_kind":"executed","reason":"` + strings.Repeat("a", 501) + `"}`},
		{"wrong ledger", reviewedPath, `{"reason":"test","record_kind":"queued"}`},
		{"unknown", reviewedPath, `{"reason":"test","record_kind":"executed","sql":"ignored"}`},
		{"shared", detailScopeURL + "/rollback?database=all", reviewedReason},
		{"missing", detailScopeURL + "/rollback", reviewedReason},
		{"alias", detailScopeURL + "/rollback?database=other", reviewedReason},
	} {
		w := f.post(u, tc.url, tc.body, tag)
		if w.Code != 400 && !(tc.name == "alias" && w.Code == 412) {
			t.Errorf("invalid %s: %d", tc.name, w.Code)
		}
		f.outcome(t, "success", "")
	}
	err := reserveReviewedExecution(f.mgr, f.inst, "other")(t.Context(), func() error {
		t.Fatal("stale registration reached the claim")
		return nil
	})
	if !errors.Is(err, executor.ErrRollbackChanged) {
		t.Fatalf("stale registration error %v", err)
	}
}

func TestReviewedRollbackPolicyRefusal(t *testing.T) {
	f := undoFixture(t)
	u := testAdminUser()
	key := f.tag(t, u)
	f.inst.Executor.SetExecutorEnabled(false)
	w := f.post(u, reviewedPath, reviewedReason, key)
	if w.Code != 409 || !strings.Contains(w.Body.String(), "policy refused rollback") ||
		strings.Contains(w.Body.String(), "rollback_review_probe") {
		t.Fatalf("blocked response %d, want actionable policy refusal without SQL", w.Code)
	}
	f.outcome(t, "success", "")
}
