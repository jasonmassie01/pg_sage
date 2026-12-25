package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// api-security-02: an approved item refused because an earlier execution
// attempt for its finding is unresolved never ran. It is a failed run with
// that reason, not an 'indeterminate' item no operator can move on.
func TestFoundationApprovalForeignOpenAttemptHTTP(t *testing.T) {
	fx := newCardFixture(t)
	ctx := context.Background()
	if _, err := fx.pool.Exec(ctx, `INSERT INTO sage.execution_attempt
        (database_name,finding_id,content_hash,idempotency_key,operation,inverse,pre_state)
        VALUES(current_database(),$1,'fixture',$2,$3,'','{}')`, fx.findingID,
		fmt.Sprintf("finding:%d", fx.findingID), fx.sql); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = fx.pool.Exec(context.Background(), `DELETE FROM sage.execution_attempt
            WHERE idempotency_key=$1`, fmt.Sprintf("finding:%d", fx.findingID))
	})
	path := fmt.Sprintf("/api/v1/approvals/%d/approve?database=orders&wait=25", fx.queueID)
	code, body := cardCall(t, fx.router(t, operatorUser()), http.MethodPost, path,
		map[string]any{"card_hash": fx.cardHash(t)})
	reason, _ := body["error"].(string)
	if code != http.StatusOK || body["status"] != "failed" || body["executed"] != false ||
		!strings.Contains(reason, "earlier execution attempt") {
		t.Fatalf("approval with a foreign open attempt: %d %v", code, body)
	}
	if status, _ := fx.status(t); status != "failed" || fx.executions(t) != 0 {
		t.Fatalf("queue status=%q executions=%d, want failed and nothing run", status,
			fx.executions(t))
	}
}
