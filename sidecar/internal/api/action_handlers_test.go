package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/store"
)

func TestQueuedActionMapIncludesLifecycleMetadata(t *testing.T) {
	cooldownUntil := time.Date(2026, 4, 27, 12, 30, 0, 0, time.UTC)
	action := store.QueuedAction{
		ID:                 7,
		FindingID:          99,
		ActionType:         "analyze_table",
		ActionRisk:         "safe",
		Status:             "pending",
		ProposedSQL:        "ANALYZE public.orders",
		PolicyDecision:     "execute",
		Guardrails:         []string{"dedicated connection"},
		AttemptCount:       2,
		CooldownUntil:      &cooldownUntil,
		VerificationStatus: "not_started",
		ShadowToilMinutes:  15,
	}
	logID := int64(123)
	action.ActionLogID = &logID

	got := queuedActionMap(action)

	if got["action_type"] != "analyze_table" {
		t.Fatalf("action_type = %v, want analyze_table", got["action_type"])
	}
	if got["policy_decision"] != "execute" {
		t.Fatalf("policy_decision = %v, want execute", got["policy_decision"])
	}
	if got["attempt_count"] != 2 {
		t.Fatalf("attempt_count = %v, want 2", got["attempt_count"])
	}
	if got["shadow_toil_minutes"] != 15 {
		t.Fatalf("shadow_toil_minutes = %v, want 15",
			got["shadow_toil_minutes"])
	}
	if got["cooldown_until"] == nil {
		t.Fatalf("cooldown_until missing")
	}
	if got["action_log_id"] != int64(123) {
		t.Fatalf("action_log_id = %v, want 123", got["action_log_id"])
	}
	guardrails, ok := got["guardrails"].([]string)
	if !ok || len(guardrails) != 1 || guardrails[0] != "dedicated connection" {
		t.Fatalf("guardrails = %#v, want dedicated connection", got["guardrails"])
	}
}

func TestQueuedActionMapIncludesScriptOutputForDDL(t *testing.T) {
	action := store.QueuedAction{
		ID:          12,
		FindingID:   99,
		ActionType:  "create_index_concurrently",
		ActionRisk:  "moderate",
		Status:      "pending",
		ProposedSQL: "CREATE INDEX CONCURRENTLY idx_orders_customer ON public.orders(customer_id)",
		RollbackSQL: "DROP INDEX CONCURRENTLY idx_orders_customer",
	}

	got := queuedActionMap(action)

	modes, ok := got["output_modes"].([]string)
	if !ok || len(modes) != 2 || modes[1] != "generate_pr_or_script" {
		t.Fatalf("output_modes = %#v, want script mode", got["output_modes"])
	}
	script, ok := got["script_output"].(map[string]any)
	if !ok {
		t.Fatalf("script_output = %#v, want map", got["script_output"])
	}
	if script["filename"] != "99_create_index_concurrently.sql" {
		t.Fatalf("filename = %v", script["filename"])
	}
	if script["migration_sql"] != action.ProposedSQL {
		t.Fatalf("migration_sql = %v", script["migration_sql"])
	}
	if script["rollback_sql"] != action.RollbackSQL {
		t.Fatalf("rollback_sql = %v", script["rollback_sql"])
	}
	verification, ok := script["verification_sql"].([]string)
	if !ok || len(verification) == 0 {
		t.Fatalf("verification_sql = %#v, want non-empty list",
			script["verification_sql"])
	}
	if script["pr_title"] == "" || script["pr_body"] == "" {
		t.Fatalf("expected PR title/body in script_output: %#v", script)
	}
	labels, ok := script["risk_labels"].([]string)
	if !ok || len(labels) == 0 || labels[0] != action.ActionRisk {
		t.Fatalf("risk_labels = %#v, want action risk label",
			script["risk_labels"])
	}
}

func TestQueuedActionMapWithReadinessIncludesDeferReason(t *testing.T) {
	pool, ctx := phase2RequireDB(t)
	phase2CleanTables(t, pool, ctx)
	cfg := &config.Config{}
	cfg.Trust.Level = "autonomous"
	outsideHour := (time.Now().UTC().Hour() + 2) % 24
	cfg.Trust.MaintenanceWindow = fmt.Sprintf("0 %d * * *", outsideHour)
	exec := executor.New(pool, cfg, time.Now().Add(-40*24*time.Hour),
		func(string, string, ...any) {})
	exec.EnableStandingPolicyDocument(policy.UnattendedProfile(), nil)
	action := store.QueuedAction{
		ID:          12,
		FindingID:   99,
		ActionType:  "create_index_concurrently",
		ActionRisk:  "moderate",
		Status:      "pending",
		ProposedSQL: "CREATE INDEX CONCURRENTLY idx_orders_customer ON public.orders(customer_id)",
		ExpiresAt:   time.Now().UTC().Add(24 * time.Hour),
	}

	got := queuedActionMapWithReadiness(action, exec)

	if got["eligible"] != false {
		t.Fatalf("eligible = %v, want false", got["eligible"])
	}
	if got["defer_reason"] != "outside maintenance window" {
		t.Fatalf("defer_reason = %v", got["defer_reason"])
	}
	if got["blocked_reason"] != "outside maintenance window" {
		t.Fatalf("blocked_reason = %v", got["blocked_reason"])
	}
	if _, ok := got["policy_detail"].(executor.ActionPolicyDecision); !ok {
		t.Fatalf("policy_detail = %#v, want policy decision", got["policy_detail"])
	}
}

func TestQueuedActionMapWithReadinessIncludesRollbackClass(t *testing.T) {
	cfg := &config.Config{}
	cfg.Trust.Level = "autonomous"
	cfg.Trust.MaintenanceWindow = "always"
	pool, ctx := phase2RequireDB(t)
	phase2CleanTables(t, pool, ctx)
	exec := executor.New(pool, cfg, time.Now().Add(-40*24*time.Hour),
		func(string, string, ...any) {})
	exec.EnableStandingPolicyDocument(policy.UnattendedProfile(), nil)
	action := store.QueuedAction{
		ID:          13,
		FindingID:   101,
		ActionRisk:  "high",
		Status:      "pending",
		ProposedSQL: "ALTER TABLE public.orders ALTER COLUMN amount TYPE numeric",
		ExpiresAt:   time.Now().UTC().Add(24 * time.Hour),
	}

	got := queuedActionMapWithReadiness(action, exec)

	if got["rollback_class"] != "forward_fix_only" {
		t.Fatalf("rollback_class = %v, want forward_fix_only",
			got["rollback_class"])
	}
	// The executor validator refuses column type changes, so an operator
	// approval could never execute it; readiness now says so up front.
	reason, _ := got["defer_reason"].(string)
	if got["eligible"] != false || !strings.Contains(reason, "ALTER TABLE sub-command") {
		t.Fatalf("eligible = %v reason = %q, want validator refusal", got["eligible"], reason)
	}
}

// --- approveActionHandler ---

func TestApproveActionHandler_BlocksDeferredActionBeforeExecution(t *testing.T) {
	pool, ctx := phase2RequireDB(t)
	phase2CleanTables(t, pool, ctx)
	findingID := insertActionHandlerFinding(t, pool, ctx, "public.orders")
	actionStore := store.NewActionStore(pool)
	actionID, err := actionStore.ProposeWithMetadata(
		ctx, nil, findingID,
		"CREATE INDEX CONCURRENTLY idx_orders_customer ON public.orders(customer_id)",
		"DROP INDEX CONCURRENTLY idx_orders_customer",
		"moderate",
		store.ActionProposalMetadata{
			ActionType:     "create_index_concurrently",
			PolicyDecision: "queue_for_approval",
		})
	if err != nil {
		t.Fatalf("propose action: %v", err)
	}
	cfg := &config.Config{}
	cfg.Trust.Level = "autonomous"
	cfg.Trust.MaintenanceWindow = "not-a-window"
	exec := executor.New(pool, cfg, time.Now().Add(-40*24*time.Hour),
		func(string, string, ...any) {})
	if err := exec.EnableStandingPolicy(ctx, "unattended", nil); err != nil {
		t.Fatalf("enable standing policy: %v", err)
	}
	handler := approveActionHandler(actionStore, exec)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/actions/{id}/approve", handler)
	req := httptest.NewRequest("POST",
		fmt.Sprintf("/api/v1/actions/%d/approve", actionID), nil)
	req = withUser(req, testAdminUser())
	w := httptest.NewRecorder()

	mux.ServeHTTP(w, req)

	if w.Code != http.StatusConflict {
		t.Fatalf("status: got %d, body %s", w.Code, w.Body.String())
	}
	var resp map[string]string
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !strings.Contains(resp["error"], "outside maintenance window") {
		t.Fatalf("error = %q", resp["error"])
	}
	var status, reason string
	err = pool.QueryRow(ctx,
		`SELECT status, reason FROM sage.action_queue WHERE id = $1`,
		actionID).Scan(&status, &reason)
	if err != nil {
		t.Fatalf("query action status: %v", err)
	}
	if status != "blocked" {
		t.Fatalf("status after blocked approve = %q, want blocked", status)
	}
	if reason != "outside maintenance window" {
		t.Fatalf("reason after blocked approve = %q", reason)
	}
	var actionLogs int
	err = pool.QueryRow(ctx,
		`SELECT count(*) FROM sage.action_log WHERE finding_id = $1`,
		findingID).Scan(&actionLogs)
	if err != nil {
		t.Fatalf("query action log count: %v", err)
	}
	if actionLogs != 0 {
		t.Fatalf("action logs = %d, want 0", actionLogs)
	}
}

func TestApproveActionHandler_PersistsResolvedEphemeralOutcome(t *testing.T) {
	pool, ctx := phase2RequireDB(t)
	phase2CleanTables(t, pool, ctx)
	findingID := insertActionHandlerFinding(t, pool, ctx, "public.orders")
	actionStore := store.NewActionStore(pool)
	actionID, err := actionStore.ProposeWithMetadata(
		ctx, nil, findingID,
		"ANALYZE public.orders", "", "safe",
		store.ActionProposalMetadata{
			ActionType:     "analyze_table",
			PolicyDecision: "execute",
		})
	if err != nil {
		t.Fatalf("propose action: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`UPDATE sage.findings SET resolved_at = now()
		  WHERE id = $1`, findingID); err != nil {
		t.Fatalf("resolve finding: %v", err)
	}
	cfg := &config.Config{}
	cfg.Trust.Level = "advisory"
	exec := executor.New(pool, cfg, time.Now().Add(-10*24*time.Hour),
		func(string, string, ...any) {})
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/actions/{id}/approve",
		approveActionHandler(actionStore, exec))
	req := httptest.NewRequest("POST",
		fmt.Sprintf("/api/v1/actions/%d/approve", actionID), nil)
	req = withUser(req, testAdminUser())
	w := httptest.NewRecorder()

	mux.ServeHTTP(w, req)

	if w.Code != http.StatusConflict {
		t.Fatalf("status: got %d, body %s", w.Code, w.Body.String())
	}
	var status, reason string
	err = pool.QueryRow(ctx,
		`SELECT status, reason FROM sage.action_queue WHERE id = $1`,
		actionID).Scan(&status, &reason)
	if err != nil {
		t.Fatalf("query action queue: %v", err)
	}
	if status != "resolved_ephemeral" {
		t.Fatalf("status = %q, want resolved_ephemeral", status)
	}
	if reason != "underlying evidence disappeared" {
		t.Fatalf("reason = %q", reason)
	}
}

func TestApproveActionHandler_PersistsExpiredReadinessOutcome(t *testing.T) {
	pool, ctx := phase2RequireDB(t)
	phase2CleanTables(t, pool, ctx)
	findingID := insertActionHandlerFinding(t, pool, ctx, "public.orders")
	actionStore := store.NewActionStore(pool)
	expiresAt := time.Now().UTC().Add(-time.Hour)
	actionID, err := actionStore.ProposeWithMetadata(
		ctx, nil, findingID,
		"ANALYZE public.orders", "", "safe",
		store.ActionProposalMetadata{
			ActionType:     "analyze_table",
			PolicyDecision: "execute",
			ExpiresAt:      &expiresAt,
		})
	if err != nil {
		t.Fatalf("propose action: %v", err)
	}
	cfg := &config.Config{}
	cfg.Trust.Level = "advisory"
	exec := executor.New(pool, cfg, time.Now().Add(-10*24*time.Hour),
		func(string, string, ...any) {})
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/actions/{id}/approve",
		approveActionHandler(actionStore, exec))
	req := httptest.NewRequest("POST",
		fmt.Sprintf("/api/v1/actions/%d/approve", actionID), nil)
	req = withUser(req, testAdminUser())
	w := httptest.NewRecorder()

	mux.ServeHTTP(w, req)

	if w.Code != http.StatusConflict {
		t.Fatalf("status: got %d, body %s", w.Code, w.Body.String())
	}
	var status, reason string
	err = pool.QueryRow(ctx,
		`SELECT status, reason FROM sage.action_queue WHERE id = $1`,
		actionID).Scan(&status, &reason)
	if err != nil {
		t.Fatalf("query action queue: %v", err)
	}
	if status != "expired" {
		t.Fatalf("status = %q, want expired", status)
	}
	if reason != "action proposal expired" {
		t.Fatalf("reason = %q", reason)
	}
}

func TestApproveActionHandler_InvalidID(t *testing.T) {
	handler := approveActionHandler(nil, nil)

	mux := http.NewServeMux()
	mux.HandleFunc(
		"POST /api/v1/actions/{id}/approve", handler)

	req := httptest.NewRequest(
		"POST", "/api/v1/actions/abc/approve", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status: got %d, want 400", w.Code)
	}

	var resp map[string]string
	json.NewDecoder(w.Body).Decode(&resp)
	if resp["error"] != "invalid action id" {
		t.Errorf("error: got %q, want 'invalid action id'",
			resp["error"])
	}
}

func TestApproveActionHandler_NoAuth(t *testing.T) {
	handler := approveActionHandler(nil, nil)

	mux := http.NewServeMux()
	mux.HandleFunc(
		"POST /api/v1/actions/{id}/approve", handler)

	req := httptest.NewRequest(
		"POST", "/api/v1/actions/1/approve", nil)
	// No user in context.
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status: got %d, want 401", w.Code)
	}

	var resp map[string]string
	json.NewDecoder(w.Body).Decode(&resp)
	if resp["error"] != "authentication required" {
		t.Errorf("error: got %q, want 'authentication required'",
			resp["error"])
	}
}

func TestApproveActionHandler_ContentType(t *testing.T) {
	handler := approveActionHandler(nil, nil)

	mux := http.NewServeMux()
	mux.HandleFunc(
		"POST /api/v1/actions/{id}/approve", handler)

	req := httptest.NewRequest(
		"POST", "/api/v1/actions/abc/approve", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	ct := w.Header().Get("Content-Type")
	if ct != "application/json" {
		t.Errorf("Content-Type: got %q, want application/json",
			ct)
	}
}

// --- rejectActionHandler ---

func TestRejectActionHandler_InvalidID(t *testing.T) {
	handler := rejectActionHandler(nil)

	mux := http.NewServeMux()
	mux.HandleFunc(
		"POST /api/v1/actions/{id}/reject", handler)

	req := httptest.NewRequest(
		"POST", "/api/v1/actions/xyz/reject",
		strings.NewReader(`{"reason":"test"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status: got %d, want 400", w.Code)
	}

	var resp map[string]string
	json.NewDecoder(w.Body).Decode(&resp)
	if resp["error"] != "invalid action id" {
		t.Errorf("error: got %q, want 'invalid action id'",
			resp["error"])
	}
}

func TestRejectActionHandler_NoAuth(t *testing.T) {
	handler := rejectActionHandler(nil)

	mux := http.NewServeMux()
	mux.HandleFunc(
		"POST /api/v1/actions/{id}/reject", handler)

	req := httptest.NewRequest(
		"POST", "/api/v1/actions/1/reject",
		strings.NewReader(`{"reason":"test"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status: got %d, want 401", w.Code)
	}

	var resp map[string]string
	json.NewDecoder(w.Body).Decode(&resp)
	if resp["error"] != "authentication required" {
		t.Errorf("error: got %q, want 'authentication required'",
			resp["error"])
	}
}

func TestRejectActionHandler_MalformedJSON(t *testing.T) {
	handler := rejectActionHandler(nil)

	mux := http.NewServeMux()
	mux.HandleFunc(
		"POST /api/v1/actions/{id}/reject", handler)

	req := httptest.NewRequest(
		"POST", "/api/v1/actions/1/reject",
		strings.NewReader("bad json"))
	req.Header.Set("Content-Type", "application/json")
	req = withUser(req, testAdminUser())
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status: got %d, want 400", w.Code)
	}

	var resp map[string]string
	json.NewDecoder(w.Body).Decode(&resp)
	if resp["error"] != "invalid JSON" {
		t.Errorf("error: got %q, want 'invalid JSON'",
			resp["error"])
	}
}

// --- manualExecuteHandler ---

func TestManualExecuteHandler_NoAuth(t *testing.T) {
	handler := manualExecuteHandler(nil)

	w := doRequest(
		handler, "POST", "/api/v1/actions/execute", "{}")

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status: got %d, want 401", w.Code)
	}

	var resp map[string]string
	json.NewDecoder(w.Body).Decode(&resp)
	if resp["error"] != "authentication required" {
		t.Errorf("error: got %q, want 'authentication required'",
			resp["error"])
	}
}

func TestManualExecuteHandler_MalformedJSON(t *testing.T) {
	handler := manualExecuteHandler(nil)

	w := doRequestWithUser(
		handler, "POST", "/api/v1/actions/execute",
		"bad json", testAdminUser())

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status: got %d, want 400", w.Code)
	}

	var resp map[string]string
	json.NewDecoder(w.Body).Decode(&resp)
	if resp["error"] != "invalid JSON" {
		t.Errorf("error: got %q, want 'invalid JSON'",
			resp["error"])
	}
}

func TestManualExecuteHandler_MissingFindingID(t *testing.T) {
	handler := manualExecuteHandler(nil)

	w := doRequestWithUser(
		handler, "POST", "/api/v1/actions/execute",
		`{"sql":"CREATE INDEX ..."}`, testAdminUser())

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status: got %d, want 400", w.Code)
	}

	var resp map[string]string
	json.NewDecoder(w.Body).Decode(&resp)
	if resp["error"] != "finding_id and sql are required" {
		t.Errorf("error: got %q, want 'finding_id and sql "+
			"are required'", resp["error"])
	}
}

func TestManualExecuteHandler_MissingSQL(t *testing.T) {
	handler := manualExecuteHandler(nil)

	w := doRequestWithUser(
		handler, "POST", "/api/v1/actions/execute",
		`{"finding_id":42}`, testAdminUser())

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status: got %d, want 400", w.Code)
	}

	var resp map[string]string
	json.NewDecoder(w.Body).Decode(&resp)
	if resp["error"] != "finding_id and sql are required" {
		t.Errorf("error: got %q", resp["error"])
	}
}

func TestManualExecuteHandler_ZeroFindingID(t *testing.T) {
	handler := manualExecuteHandler(nil)

	w := doRequestWithUser(
		handler, "POST", "/api/v1/actions/execute",
		`{"finding_id":0,"sql":"SELECT 1"}`, testAdminUser())

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status: got %d, want 400", w.Code)
	}

	var resp map[string]string
	json.NewDecoder(w.Body).Decode(&resp)
	if resp["error"] != "finding_id and sql are required" {
		t.Errorf("error: got %q", resp["error"])
	}
}

func TestManualExecuteHandler_EmptySQL(t *testing.T) {
	handler := manualExecuteHandler(nil)

	w := doRequestWithUser(
		handler, "POST", "/api/v1/actions/execute",
		`{"finding_id":42,"sql":""}`, testAdminUser())

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status: got %d, want 400", w.Code)
	}
}

func TestManualExecuteHandler_EmptyBody(t *testing.T) {
	handler := manualExecuteHandler(nil)

	w := doRequestWithUser(
		handler, "POST", "/api/v1/actions/execute",
		`{}`, testAdminUser())

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status: got %d, want 400", w.Code)
	}
}

// --- queuedActionMap ---

func TestQueuedActionMap(t *testing.T) {
	dbID := 5
	action := store.QueuedAction{
		ID:          1,
		DatabaseID:  &dbID,
		FindingID:   42,
		ProposedSQL: "CREATE INDEX idx_test ON t(a)",
		RollbackSQL: "DROP INDEX idx_test",
		ActionRisk:  "safe",
		Status:      "pending",
	}

	m := queuedActionMap(action)

	if m["id"] != 1 {
		t.Errorf("id: got %v, want 1", m["id"])
	}
	if m["finding_id"] != 42 {
		t.Errorf("finding_id: got %v, want 42",
			m["finding_id"])
	}
	if m["proposed_sql"] != "CREATE INDEX idx_test ON t(a)" {
		t.Errorf("proposed_sql: got %v",
			m["proposed_sql"])
	}
	if m["rollback_sql"] != "DROP INDEX idx_test" {
		t.Errorf("rollback_sql: got %v",
			m["rollback_sql"])
	}
	if m["action_risk"] != "safe" {
		t.Errorf("action_risk: got %v", m["action_risk"])
	}
	if m["status"] != "pending" {
		t.Errorf("status: got %v", m["status"])
	}
	if *(m["database_id"].(*int)) != 5 {
		t.Errorf("database_id: got %v", m["database_id"])
	}
}

func TestQueuedActionMap_NilDatabaseID(t *testing.T) {
	action := store.QueuedAction{
		ID:         1,
		DatabaseID: nil,
		FindingID:  42,
		ActionRisk: "moderate",
		Status:     "approved",
	}

	m := queuedActionMap(action)

	// database_id is a *int stored as any — typed nil (*int)(nil)
	// is not equal to untyped nil, so use reflect.
	dbID := m["database_id"]
	if dbID != nil && dbID != (*int)(nil) {
		t.Errorf("database_id: expected nil *int, got %v",
			m["database_id"])
	}
}

func TestQueuedActionMap_EmptyStrings(t *testing.T) {
	action := store.QueuedAction{
		ID:          1,
		ProposedSQL: "",
		RollbackSQL: "",
		Reason:      "",
	}

	m := queuedActionMap(action)

	if m["proposed_sql"] != "" {
		t.Errorf("proposed_sql: got %v", m["proposed_sql"])
	}
	if m["rollback_sql"] != "" {
		t.Errorf("rollback_sql: got %v", m["rollback_sql"])
	}
	if m["reason"] != "" {
		t.Errorf("reason: got %v", m["reason"])
	}
}

func TestQueuedActionMap_AllFields(t *testing.T) {
	action := store.QueuedAction{}
	m := queuedActionMap(action)

	// Verify all expected keys are present.
	expectedKeys := []string{
		"id", "database_id", "finding_id", "proposed_sql",
		"rollback_sql", "action_risk", "status",
		"proposed_at", "decided_by", "decided_at",
		"expires_at", "reason",
		"run_state", "result_state", "label", "result_text",
	}
	for _, key := range expectedKeys {
		if _, ok := m[key]; !ok {
			t.Errorf("missing key %q in queuedActionMap",
				key)
		}
	}

	// Verify no extra keys.
	if len(m) != len(expectedKeys) {
		t.Errorf("expected %d keys, got %d",
			len(expectedKeys), len(m))
	}
}

// --- pendingActionsHandler ---
// Requires a real ActionStore. Only the query param parsing can
// be tested without a DB.

func TestFindingPendingActionsHandler_InvalidID(t *testing.T) {
	handler := findingPendingActionsHandler(&ActionDeps{})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/findings/{id}/pending-actions", handler)

	req := httptest.NewRequest("GET",
		"/api/v1/findings/not-an-id/pending-actions", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status: got %d, want 400", w.Code)
	}
	var resp map[string]string
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp["error"] != "invalid finding id" {
		t.Errorf("error: got %q, want invalid finding id", resp["error"])
	}
}

func TestFindingPendingActionsHandler_EmptyAndScopedByFinding(t *testing.T) {
	pool, ctx := phase2RequireDB(t)
	phase2CleanTables(t, pool, ctx)

	firstID := insertActionHandlerFinding(t, pool, ctx, "pending_first")
	secondID := insertActionHandlerFinding(t, pool, ctx, "pending_second")
	actionStore := store.NewActionStore(pool)
	_, err := actionStore.Propose(ctx, nil, firstID,
		"CREATE INDEX idx_pending_first ON public.pending_first(id)",
		"DROP INDEX idx_pending_first", "safe")
	if err != nil {
		t.Fatalf("propose first action: %v", err)
	}
	_, err = actionStore.Propose(ctx, nil, secondID,
		"CREATE INDEX idx_pending_second ON public.pending_second(id)",
		"DROP INDEX idx_pending_second", "safe")
	if err != nil {
		t.Fatalf("propose second action: %v", err)
	}

	handler := findingPendingActionsHandler(&ActionDeps{Store: actionStore})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/findings/{id}/pending-actions", handler)

	req := httptest.NewRequest("GET",
		"/api/v1/findings/99999/pending-actions", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("empty status: got %d, body %s", w.Code, w.Body.String())
	}
	var emptyResp map[string]any
	if err := json.NewDecoder(w.Body).Decode(&emptyResp); err != nil {
		t.Fatalf("decode empty: %v", err)
	}
	if emptyResp["total"].(float64) != 0 {
		t.Fatalf("empty total: got %v, want 0", emptyResp["total"])
	}
	if len(emptyResp["pending"].([]any)) != 0 {
		t.Fatalf("empty pending: got %#v", emptyResp["pending"])
	}

	req = httptest.NewRequest("GET",
		"/api/v1/findings/"+itoa(firstID)+"/pending-actions", nil)
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("scoped status: got %d, body %s", w.Code, w.Body.String())
	}
	var resp map[string]any
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode scoped: %v", err)
	}
	if resp["total"].(float64) != 1 {
		t.Fatalf("scoped total: got %v, want 1", resp["total"])
	}
	pending := resp["pending"].([]any)
	action := pending[0].(map[string]any)
	if action["finding_id"].(float64) != float64(firstID) {
		t.Errorf("finding_id: got %v, want %d",
			action["finding_id"], firstID)
	}
}

func TestFindingPendingActionsHandler_StoreError(t *testing.T) {
	pool, ctx := phase2RequireDB(t)
	phase2CleanTables(t, pool, ctx)

	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	handler := findingPendingActionsHandler(&ActionDeps{
		Store: store.NewActionStore(pool),
	})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/findings/{id}/pending-actions", handler)

	req := httptest.NewRequest("GET",
		"/api/v1/findings/1/pending-actions", nil).WithContext(cctx)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)

	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status: got %d, want 500, body %s",
			w.Code, w.Body.String())
	}
}

func TestFindingPendingActionsHandler_FleetFilterAndUnknownDatabase(t *testing.T) {
	pool, ctx := phase2RequireDB(t)
	phase2CleanTables(t, pool, ctx)

	findingID := insertActionHandlerFinding(t, pool, ctx, "fleet_pending")
	actionStore := store.NewActionStore(pool)
	_, err := actionStore.Propose(ctx, nil, findingID,
		"CREATE INDEX idx_fleet_pending ON public.fleet_pending(id)",
		"DROP INDEX idx_fleet_pending", "safe")
	if err != nil {
		t.Fatalf("propose action: %v", err)
	}
	mgr := fleet.NewManager(&config.Config{Mode: "fleet"})
	mgr.RegisterInstance(&fleet.DatabaseInstance{
		Name: "alpha", Pool: pool,
		Config: config.DatabaseConfig{Name: "alpha"},
	})
	mgr.RegisterInstance(&fleet.DatabaseInstance{
		Name: "offline", Pool: nil,
		Config: config.DatabaseConfig{Name: "offline"},
	})
	handler := findingPendingActionsHandler(&ActionDeps{Fleet: mgr})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/findings/{id}/pending-actions", handler)

	req := httptest.NewRequest("GET",
		"/api/v1/findings/"+itoa(findingID)+
			"/pending-actions?database=unknown",
		nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown database status: got %d, want 404", w.Code)
	}

	req = httptest.NewRequest("GET",
		"/api/v1/findings/"+itoa(findingID)+
			"/pending-actions?database=alpha",
		nil)
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("fleet status: got %d, body %s", w.Code, w.Body.String())
	}
	var resp map[string]any
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode fleet: %v", err)
	}
	if resp["total"].(float64) != 1 {
		t.Fatalf("fleet total: got %v, want 1", resp["total"])
	}
	action := resp["pending"].([]any)[0].(map[string]any)
	if action["database_name"] != "alpha" {
		t.Errorf("database_name: got %v, want alpha",
			action["database_name"])
	}
}

// --- rollbackActionHandler ---

func TestRollbackActionHandler_RequestValidation(t *testing.T) {
	handler := rollbackActionHandler(nil)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/actions/{id}/rollback", handler)

	req := httptest.NewRequest("POST",
		"/api/v1/actions/1/rollback", strings.NewReader(`{}`))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unauth status: got %d, want 401", w.Code)
	}

	req = httptest.NewRequest("POST",
		"/api/v1/actions/bad/rollback", strings.NewReader(`{}`))
	req = withUser(req, testAdminUser())
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid id status: got %d, want 400", w.Code)
	}

	req = httptest.NewRequest("POST",
		"/api/v1/actions/1/rollback", strings.NewReader(`bad json`))
	req = withUser(req, testAdminUser())
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("malformed JSON status: got %d, want 400", w.Code)
	}
}

func TestRollbackActionHandler_StateTransitions(t *testing.T) {
	pool, ctx := phase2RequireDB(t)
	phase2CleanTables(t, pool, ctx)

	exec := executor.New(pool, &config.Config{
		Trust: config.TrustConfig{Level: "advisory"},
	}, time.Now(),
		func(string, string, ...any) {})
	// The operator rollback is a standing-gate decision (policy-05); production
	// always installs the gate.
	exec.EnableStandingPolicyDocument(policy.UnattendedProfile(), nil)
	handler := rollbackActionHandler(exec)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/actions/{id}/rollback", handler)

	missingRollbackID := insertActionLogForRollback(t, pool, ctx,
		nil, "success")
	w := rollbackRequest(t, mux, missingRollbackID, `{"reason":"x"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("missing rollback status: got %d, want 400", w.Code)
	}

	alreadyID := insertActionLogForRollback(t, pool, ctx,
		stringPtr("ANALYZE"), "rolled_back")
	w = rollbackRequest(t, mux, alreadyID, `{"reason":"x"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("already rolled back status: got %d, want 400", w.Code)
	}

	// A rollback the standing gate can type (policy-05).
	successID := insertActionLogForRollback(t, pool, ctx,
		stringPtr("ANALYZE "+rollbackProbeTable(t, pool, ctx)), "success")
	w = rollbackRequest(t, mux, successID, `{"reason":"   "}`)
	if w.Code != http.StatusOK {
		t.Fatalf("success status: got %d, body %s",
			w.Code, w.Body.String())
	}
	var resp map[string]any
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode success: %v", err)
	}
	if resp["status"] != "rolled_back" {
		t.Errorf("response status: got %v, want rolled_back", resp["status"])
	}
	var outcome, reason string
	err := pool.QueryRow(ctx,
		`SELECT outcome, rollback_reason
		   FROM sage.action_log WHERE id = $1`,
		successID).Scan(&outcome, &reason)
	if err != nil {
		t.Fatalf("query action log: %v", err)
	}
	if outcome != "rolled_back" {
		t.Errorf("outcome: got %s, want rolled_back", outcome)
	}
	if reason != "manual rollback" {
		t.Errorf("reason: got %q, want manual rollback", reason)
	}
}

// --- pendingCountHandler ---
// Requires a real ActionStore. No request validation to test.

func insertActionHandlerFinding(
	t *testing.T, pool *pgxpool.Pool, ctx context.Context,
	objectID string,
) int {
	t.Helper()
	var id int
	err := pool.QueryRow(ctx,
		`INSERT INTO sage.findings
		 (category, severity, title, detail, status,
		  object_identifier)
		 VALUES ('action_handler', 'warning', 'Action handler test',
		  '{}', 'open', $1)
		 RETURNING id`,
		objectID).Scan(&id)
	if err != nil {
		t.Fatalf("insert finding: %v", err)
	}
	return id
}

func insertActionLogForRollback(
	t *testing.T, pool *pgxpool.Pool, ctx context.Context,
	rollbackSQL *string, outcome string,
) int64 {
	t.Helper()
	var id int64
	err := pool.QueryRow(ctx,
		`INSERT INTO sage.action_log
		 (action_type, sql_executed, rollback_sql, outcome)
		 VALUES ('manual', 'SET work_mem = ''8MB''', $1, $2)
		 RETURNING id`,
		rollbackSQL, outcome).Scan(&id)
	if err != nil {
		t.Fatalf("insert action log: %v", err)
	}
	return id
}

func rollbackRequest(
	t *testing.T, mux *http.ServeMux, id int64, body string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST",
		"/api/v1/actions/"+fmt.Sprintf("%d", id)+"/rollback",
		strings.NewReader(body))
	req = withUser(req, testAdminUser())
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w
}

func stringPtr(s string) *string {
	return &s
}
