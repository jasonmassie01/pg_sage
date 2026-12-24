package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func bindingCardURL(fx *cardFixture, verb string) string {
	return fmt.Sprintf("/api/v1/approvals/%d%s?database=orders", fx.queueID, verb)
}

// Use only the local SQL and standing-policy fixture. No chat channels or deliveries.
func outsideWindowCard(t *testing.T, narrowed bool) *cardFixture {
	t.Helper()
	fx := &chatCardFixture{cardFixture: newCardFixture(t)}
	fx.useModerateItem(t, narrowed)
	return fx.cardFixture
}

func TestApprovalCardBindingWindowOnly(t *testing.T) {
	fx := outsideWindowCard(t, false)
	h := fx.router(t, operatorUser())
	path := bindingCardURL(fx, "")
	code, one := cardCall(t, h, http.MethodGet, path, nil)
	card, _ := one["card"].(map[string]any)
	policy, _ := one["policy_detail"].(map[string]any)
	if code != http.StatusOK || one["eligible"] != false || len(policy) != 1 ||
		policy["window_only"] != true || one["defer_reason"] == nil ||
		card["status"] != "pending" || card["database"] != "orders" {
		t.Fatalf("window-only GET = %d, eligible %v, policy %v, reason %v",
			code, one["eligible"], policy, one["defer_reason"])
	}
	if status, _ := fx.status(t); status != "pending" || fx.executions(t) != 0 {
		t.Fatalf("GET changed state to %s or ran SQL", status)
	}
	code, body := cardCall(t, h, http.MethodPost, bindingCardURL(fx, "/approve"),
		map[string]any{"card_hash": card["card_hash"]})
	if code != http.StatusOK || body["status"] != "scheduled" ||
		body["executed"] != false || body["run_after"] == nil || fx.executions(t) != 0 {
		t.Fatalf("approval = %d, status %v, executed %v", code, body["status"], body["executed"])
	}
	code, one = cardCall(t, h, http.MethodGet, path, nil)
	if code != http.StatusOK || one["eligible"] != false || one["schedule"] == nil ||
		one["policy_detail"] != nil {
		t.Fatalf("reread = %d, policy %v, schedule %v", code, one["policy_detail"], one["schedule"])
	}
}

func TestApprovalCardBindingOtherHolds(t *testing.T) {
	for _, name := range []string{"resolved", "class", "ready", "expired"} {
		t.Run(name, func(t *testing.T) {
			var fx *cardFixture
			if name == "resolved" || name == "class" {
				fx = outsideWindowCard(t, name == "class")
			} else {
				fx = newCardFixture(t)
			}
			if name == "resolved" {
				_, err := fx.pool.Exec(t.Context(), `UPDATE sage.findings
					SET status = 'resolved', resolved_at = now() WHERE id = $1`, fx.findingID)
				if err != nil {
					t.Fatal(err)
				}
			}
			if name == "expired" {
				_, err := fx.pool.Exec(t.Context(), `UPDATE sage.action_queue
					SET expires_at = now() - interval '1 minute' WHERE id = $1`, fx.queueID)
				if err != nil {
					t.Fatal(err)
				}
			}
			h := fx.router(t, operatorUser())
			code, one := cardCall(t, h, http.MethodGet, bindingCardURL(fx, ""), nil)
			if code != http.StatusOK || one["eligible"] != (name == "ready") ||
				one["policy_detail"] != nil {
				t.Fatalf("GET = %d, eligible %v, policy %v", code, one["eligible"], one["policy_detail"])
			}
			if name != "ready" && one["defer_reason"] == nil {
				t.Fatal("missing reason for hold")
			}
			if status, _ := fx.status(t); status != "pending" || fx.executions(t) != 0 {
				t.Fatalf("GET mutated %s or ran SQL", status)
			}
		})
	}
}

func TestApprovalCardBindingAmbiguousDatabase(t *testing.T) {
	fx := newCardFixture(t)
	h := fx.router(t, operatorUser())
	for _, source := range []string{"/api/v1/approvals?database=orders", bindingCardURL(fx, "")} {
		for _, suffix := range []string{"&database=orders", "&database=billing", "&database=%zz"} {
			code, body := cardCall(t, h, http.MethodGet, source+suffix, nil)
			if code != http.StatusBadRequest || body["error"] == nil ||
				body["card"] != nil || body["cards"] != nil {
				t.Errorf("%s%s = %d, want explicit scope refusal", source, suffix, code)
			}
		}
	}
	path := bindingCardURL(fx, "/approve") + "&database=billing"
	code, body := cardCall(t, h, http.MethodPost, path, map[string]any{"card_hash": fx.cardHash(t)})
	if code != http.StatusBadRequest || body["error"] == nil || fx.executions(t) != 0 {
		t.Fatalf("ambiguous approval = %d, executions %d", code, fx.executions(t))
	}
}

func TestApprovalCardBindingConcurrentReads(t *testing.T) {
	fx := outsideWindowCard(t, false)
	h := fx.router(t, operatorUser())
	path := bindingCardURL(fx, "")
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
			if w.Code != http.StatusOK ||
				!strings.Contains(w.Header().Get("Cache-Control"), "no-store") ||
				!strings.Contains(w.Body.String(), `"window_only":true`) {
				t.Errorf("read = %d, cache %q, want private fresh window data",
					w.Code, w.Header().Get("Cache-Control"))
			}
		})
	}
	wg.Wait()
	if status, _ := fx.status(t); status != "pending" || fx.executions(t) != 0 {
		t.Fatalf("concurrent reads mutated %s or ran SQL", status)
	}
}
