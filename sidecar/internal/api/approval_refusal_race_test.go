package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/store"
)

// Commit the winning approval between the loser's pending read and evidence
// check. The winner uses the original pool so its own reads do not run the hook.
func TestApprovalRefusalAfterConcurrentExecution(t *testing.T) {
	fx := newCardFixture(t)
	winner := bearerCardRouter(fx, "moderate")
	hash := fx.cardHash(t)
	withCardRowHook(t, fx, func() {
		code, body := bearerApprove(t, winner, fx.queueID, hash)
		if code != http.StatusOK || !strings.Contains(body, "executed:true") {
			t.Fatalf("winning approval: %d %s", code, body)
		}
	})
	as := store.NewActionStore(fx.mgr.GetInstance("orders").Pool)
	body, refused := approveAndRunExpecting(t.Context(), as, fx.exec, fx.queueID, 31, fx.sql)
	if body != nil || refused == nil {
		t.Fatalf("second approval: body=%v refused=%v", body, refused)
	}
	w := httptest.NewRecorder()
	refused.writeCode(w, fx.queueID)
	if !errors.Is(refused.approveErr, store.ErrNotPending) {
		t.Errorf("expected the shared single-use refusal, got %v", refused.approveErr)
	}
	legacy := httptest.NewRecorder()
	refused.write(legacy, fx.queueID)
	if legacy.Code != http.StatusConflict ||
		!strings.Contains(legacy.Body.String(), "no longer awaiting approval") {
		t.Errorf("action approval: %d %s", legacy.Code, legacy.Body.String())
	}
	if status, _ := fx.status(t); status != "executed" || fx.executions(t) != 1 {
		t.Fatalf("status=%q, executions=%d", status, fx.executions(t))
	}
	response := w.Body.String()
	if w.Code != http.StatusConflict || !strings.Contains(response, `"code":"not_pending"`) ||
		!strings.Contains(response, "no longer awaiting approval") ||
		strings.Contains(response, "evidence disappeared") {
		t.Fatalf("losing approval: %d %s", w.Code, response)
	}
}

// The winning worker can consume the evidence before it finalizes its receipt.
// The card read was pending, but the following approval read sees approved.
func TestApprovalRefusalDuringConcurrentExecution(t *testing.T) {
	fx := newCardFixture(t)
	hash := fx.cardHash(t)
	withCardRowHook(t, fx, func() {
		tag, err := fx.pool.Exec(t.Context(), `WITH winner AS (
			UPDATE sage.action_queue SET status='approved', decided_at=now(), decided_by=31
			WHERE id=$1 AND status='pending' RETURNING finding_id
		) UPDATE sage.findings SET acted_on_at=now() FROM winner WHERE id=winner.finding_id`,
			fx.queueID)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("simulate an ongoing execution: %v", err)
		}
	})
	code, body := bearerApprove(t, bearerCardRouter(fx, "moderate"), fx.queueID, hash)
	if code != http.StatusConflict || !strings.Contains(body, "code:not_pending") ||
		!strings.Contains(body, "no longer awaiting approval") {
		t.Fatalf("in-flight approval: %d %s", code, body)
	}
	// The same transition can also land after the HTTP card check.
	as := store.NewActionStore(fx.pool)
	result, refused := approveAndRunExpecting(t.Context(), as, fx.exec, fx.queueID, 31, fx.sql)
	if result != nil || refused == nil || !errors.Is(refused.approveErr, store.ErrNotPending) {
		t.Fatalf("in-flight decision: body=%v refused=%v", result, refused)
	}
	if status, _ := fx.status(t); status != "approved" || fx.executions(t) != 0 {
		t.Fatalf("status=%q, executions=%d", status, fx.executions(t))
	}
}

func TestApprovalRefusalForResolvedFindingWithoutDecision(t *testing.T) {
	fx := newCardFixture(t)
	hash := fx.cardHash(t)
	tag, err := fx.pool.Exec(t.Context(),
		`UPDATE sage.findings SET resolved_at = now() WHERE id = $1`, fx.findingID)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("resolve finding: %v", err)
	}
	code, body := bearerApprove(t, bearerCardRouter(fx, "moderate"), fx.queueID, hash)
	if code != http.StatusConflict || !strings.Contains(body, "code:not_eligible") ||
		!strings.Contains(body, "underlying evidence disappeared") {
		t.Fatalf("resolved finding: %d %s", code, body)
	}
	status, reason := fx.status(t)
	if status != "resolved_ephemeral" || reason != "underlying evidence disappeared" ||
		fx.executions(t) != 0 {
		t.Fatalf("status=%q, reason=%q, executions=%d", status, reason, fx.executions(t))
	}
}
