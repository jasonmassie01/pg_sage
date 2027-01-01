package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Restore must be safe even if the analyzer cannot reach the catalog. A deleted
// or renamed subscription can have left a suppressed legacy template behind.
func TestSignalLifecycleRestoreBeforeFreshEvidence(t *testing.T) {
	pool, ctx := phase2RequireDB(t)
	mgr := phase2MgrWithPool(pool)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/findings/{id}/unsuppress", unsuppressHandler(mgr))
	mux.HandleFunc("GET /api/v1/findings/{id}", findingDetailHandler(mgr))
	for i, advice := range []string{"ENABLE", "SKIP", "other"} {
		t.Run(advice, func(t *testing.T) {
			key := fmt.Sprintf("subscription-oid:%d", uint32(time.Now().UnixNano()))
			cat := "subscription_errors"
			if i == 1 {
				key = "subscription:legacy_orders"
			}
			if advice == "other" {
				cat = "test_restore_non_subscription"
			}
			var id int64
			err := pool.QueryRow(ctx, `INSERT INTO sage.findings
                (category,severity,object_identifier,object_type,title,
                    detail,status,recommendation)
                VALUES ($1,'warning',$2,'subscription','orders',
                    jsonb_build_object('subscription','orders','manual_sql',$3::text,
                        'approval_required','check operator approval','error_count',9),
                    'suppressed','Apply previous manual advice') RETURNING id`,
				cat, key, `ALTER SUBSCRIPTION "orders" `+advice).Scan(&id)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if _, err := pool.Exec(ctx, "DELETE FROM sage.findings WHERE id=$1", id); err != nil {
					t.Error(err)
				}
			})
			path := fmt.Sprintf("/api/v1/findings/%d", id)
			w := httptest.NewRecorder()
			req := httptest.NewRequest("POST", path+"/unsuppress?database=testdb", nil)
			mux.ServeHTTP(w, req)
			if w.Code != 200 {
				t.Fatalf("restore: %d %s", w.Code, w.Body.String())
			}
			verifySignalRestore(t, mux, path, key, advice)
		})
	}
}

func verifySignalRestore(t *testing.T, mux *http.ServeMux, path, key, advice string) {
	t.Helper()
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", path+"?database=testdb", nil))
	var f struct {
		Status, Title, Recommendation string
		Key                           string `json:"object_identifier"`
		Detail                        map[string]any
	}
	if err := json.Unmarshal(w.Body.Bytes(), &f); err != nil || w.Code != 200 || f.Status != "open" ||
		f.Key != key || f.Detail["error_count"] != float64(9) {
		t.Fatalf("readback %d: %+v %v", w.Code, f, err)
	}
	if advice == "other" {
		if f.Detail["manual_sql"] == nil || f.Title != "orders" {
			t.Fatalf("unrelated finding: %+v", f)
		}
		return
	}
	if f.Detail["manual_sql"] != nil || f.Detail["approval_required"] != nil ||
		f.Detail["evidence_pending"] != true || strings.Contains(f.Title, "orders") ||
		f.Recommendation == "Apply previous manual advice" {
		t.Fatalf("restored stale command before fresh evidence: %+v", f)
	}
}
