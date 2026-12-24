package api

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/store"
)

// The legacy monitor uses the general revert path after its grace period.
// This must still bind to the same concurrently rebuilt definition. The
// concurrent approval helper exercises both a stale hash and single use.
func TestReviewExpiredDropRecoveryHTTP(t *testing.T) {
	ctx := t.Context()
	fx := newRecoveryExecutor(t)
	action := seedInterruptedDrop(t, fx)
	if _, err := fx.pool.Exec(ctx, `UPDATE sage.action_log
 SET executed_at=now()-interval '112 days' WHERE id=$1`, action); err != nil {
		t.Fatal(err)
	}
	fx.exec.RunCycle(ctx, false)
	items, err := store.NewActionStore(fx.pool).ListPendingByFinding(ctx, fx.findingID)
	if err != nil || len(items) != 1 || items[0].RevertsActionID == nil ||
		*items[0].RevertsActionID != action || items[0].ProposedSQL != restoreOperation ||
		items[0].ActionType != executor.ActionTypeRevertAction {
		t.Fatalf("missing expired revert: %+v %v", items, err)
	}
	fx.queueID = items[0].ID
	h := fx.router(t, operatorUser())
	path := fmt.Sprintf("/api/v1/approvals/%d", fx.queueID)
	code, body := cardCall(t, h, http.MethodGet, path+"?database=orders", nil)
	card, _ := body["card"].(map[string]any)
	hash, _ := card["card_hash"].(string)
	if code != http.StatusOK || body["eligible"] != true || card["status"] != "pending" ||
		card["action_type"] != executor.ActionTypeRevertAction ||
		card["sql"] != restoreOperation || hash == "" {
		t.Fatalf("expired recovery card: %d %+v", code, body)
	}
	var expired bool
	err = fx.pool.QueryRow(ctx, `SELECT outcome='verification_expired'
 AND to_regclass('public.restore_idx') IS NULL FROM sage.action_log WHERE id=$1`,
		action).Scan(&expired)
	if err != nil || !expired {
		t.Fatalf("unexpected automatic effects on expiry: %v %v", expired, err)
	}
	approveRecoveryOnce(t, h, path+"/approve?database=orders", hash, action)
	checkRecoveryState(t, fx, action, true)
}
