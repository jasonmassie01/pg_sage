package api

import (
	"encoding/hex"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/pg-sage/sidecar/internal/approvalcard"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/store"
)

func rejectBody(hash string) map[string]any {
	return map[string]any{"reason": "  duplicate work  ", "card_hash": hash}
}

func TestApprovalRejectAliasAndRepublish(t *testing.T) {
	for _, verb := range []string{"reject", "approve", "bulk"} {
		for _, change := range []string{"alias", "republish", "raw"} {
			t.Run(verb+"/"+change, func(t *testing.T) {
				fx := newCardFixture(t)
				h := fx.router(t, operatorUser())
				hash := fx.cardHash(t)
				db := "orders"
				switch change {
				case "alias":
					db = "billing"
					fx.mgr.RegisterInstance(&fleet.DatabaseInstance{Name: db, Pool: fx.pool,
						Executor: fx.exec, Status: &fleet.InstanceStatus{}})
				case "republish":
					fx.mgr.RegisterInstance(fx.mgr.GetInstance(db))
				case "raw":
					a, err := store.NewActionStore(fx.pool).GetByID(t.Context(), fx.queueID)
					if err != nil {
						t.Fatal(err)
					}
					hash = approvalcard.ContentHash(*a)
				}
				first := bindingState(t, fx, "orders")
				second := bindingState(t, fx, db)
				checkStaleReview(t, h, fx.queueID, verb, db, hash)
				if bindingState(t, fx, "orders") != first || bindingState(t, fx, db) != second {
					t.Fatal("stale card changed a queue, finding, ledger, attempt or active target")
				}
				if change == "republish" && fx.cardHash(t) == hash {
					t.Fatal("registration reused the previous review")
				}
			})
		}
	}
}

func checkStaleReview(t *testing.T, h http.Handler, id int, verb, db, hash string) {
	t.Helper()
	if verb == "bulk" {
		items := []map[string]any{{"id": id, "database": db, "card_hash": hash}}
		code, body := cardCall(t, h, http.MethodPost, bulkApprovePath,
			map[string]any{"items": items})
		results, _ := body["results"].([]any)
		if code != http.StatusOK || len(results) != 1 || body["refused"] != float64(1) {
			t.Fatalf("stale bulk reply %d, refused %v", code, body["refused"])
		}
		r, _ := results[0].(map[string]any)
		if r["code"] != "content_changed" || r["executed"] != false || r["database"] != db {
			t.Fatalf("stale bulk decision %v for %v", r["code"], r["database"])
		}
		return
	}
	path := fmt.Sprintf("/api/v1/approvals/%d/%s?database=%s", id, verb, db)
	code, body := cardCall(t, h, http.MethodPost, path, rejectBody(hash))
	if code != http.StatusConflict || body["code"] != "content_changed" || body["ok"] == true {
		t.Fatalf("stale %s accepted or misreported, status %d code %v", verb, code, body["code"])
	}
}

func TestApprovalRejectMissingVersusEmptyFingerprint(t *testing.T) {
	for _, invalid := range []any{"", " ", nil, 2, map[string]any{}} {
		fx := newCardFixture(t)
		h := fx.router(t, operatorUser())
		old := bindingState(t, fx, "orders")
		req := map[string]any{"reason": "duplicate", "card_hash": invalid}
		code, body := cardCall(t, h, http.MethodPost, bindingCardURL(fx, "/reject"), req)
		if code != http.StatusBadRequest || body["code"] != "invalid_request" ||
			bindingState(t, fx, "orders") != old {
			t.Errorf("explicit invalid hash %#v used omission path, status %d", invalid, code)
		}
	}
	fx := newCardFixture(t)
	h := fx.router(t, operatorUser())
	code, body := cardCall(t, h, http.MethodPost, bindingCardURL(fx, "/reject"),
		map[string]any{"reason": "  duplicate work "})
	status, reason := fx.status(t)
	if code != http.StatusOK || body["ok"] != true || status != "rejected" ||
		reason != "duplicate work" || fx.executions(t) != 0 {
		t.Fatalf("legacy reason-only rejection %d, %s, %q", code, status, reason)
	}
}

func TestApprovalRejectExpiredPendingRow(t *testing.T) {
	fx := newCardFixture(t)
	if _, err := fx.pool.Exec(t.Context(), `UPDATE sage.action_queue
		SET expires_at = clock_timestamp() WHERE id = $1`, fx.queueID); err != nil {
		t.Fatal(err)
	}
	before := bindingState(t, fx, "orders")
	h := fx.router(t, operatorUser())
	code, body := cardCall(t, h, http.MethodPost, bindingCardURL(fx, "/reject"),
		rejectBody(fx.cardHash(t)))
	if code != http.StatusConflict || body["code"] != "not_pending" ||
		bindingState(t, fx, "orders") != before {
		t.Fatalf("expired queue item accepted or misreported, %d %v", code, body["code"])
	}
}

func TestApprovalRejectOneDecisionAcrossRacingOperators(t *testing.T) {
	fx := newCardFixture(t)
	h := fx.router(t, operatorUser())
	hash := fx.cardHash(t)
	if raw, err := hex.DecodeString(hash); err != nil || len(raw) != 32 {
		t.Fatal("unexpected wire format")
	}
	var wg sync.WaitGroup
	const n = 6
	codes := make(chan int, n)
	start := make(chan struct{})
	for range n {
		wg.Go(func() {
			<-start
			code, _ := cardCall(t, h, http.MethodPost, bindingCardURL(fx, "/reject"),
				rejectBody(hash))
			codes <- code
		})
	}
	close(start)
	wg.Wait()
	close(codes)
	counts := map[int]int{}
	for code := range codes {
		counts[code]++
	}
	status, reason := fx.status(t)
	var actor int
	err := fx.pool.QueryRow(t.Context(), `SELECT decided_by FROM sage.action_queue
		WHERE id = $1 AND decided_at IS NOT NULL`, fx.queueID).Scan(&actor)
	if err != nil || counts[200] != 1 || counts[409] != n-1 || status != "rejected" ||
		reason != "duplicate work" || actor != operatorUser().ID || fx.executions(t) != 0 {
		t.Fatalf("counts %v, status %s, reason %q, actor %d, err %v",
			counts, status, reason, actor, err)
	}
}
