package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The display boundary must also protect older rows before an upgraded
// analyzer has run. A historical command can never prove current identity.
func TestSignalEvidencePublicSubscriptionAdvice(t *testing.T) {
	pool, ctx := phase2RequireDB(t)
	mgr := phase2MgrWithPool(pool)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/findings/{id}", findingDetailHandler(mgr))
	mux.HandleFunc("GET /api/v1/findings", findingsListHandler(mgr))
	for _, status := range []string{"open", "suppressed", "resolved"} {
		t.Run(status, func(t *testing.T) {
			key := fmt.Sprintf("subscription-oid:%d", uint32(time.Now().UnixNano()))
			var id int64
			err := pool.QueryRow(ctx, `INSERT INTO sage.findings
                (category,severity,object_identifier,object_type,title,detail,
                 status,recommendation,recommended_sql,rollback_sql)
                VALUES ('subscription_errors','critical',$1,'subscription','orders',
                 jsonb_build_object('subscription','orders','manual_sql',$2::text,
                   'approval_required','old approval','error_count',11),
                 $3,'Re-enable orders with ALTER SUBSCRIPTION',$2,$2) RETURNING id`,
				key, `ALTER SUBSCRIPTION "orders" ENABLE;`, status).Scan(&id)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if _, err := pool.Exec(ctx, "DELETE FROM sage.findings WHERE id=$1", id); err != nil {
					t.Error(err)
				}
			})
			for _, list := range []bool{false, true} {
				row := signalEvidenceGET(t, mux, id, status, list)
				detail, _ := row["detail"].(map[string]any)
				body, _ := json.Marshal(row)
				next, _ := row["recommendation"].(string)
				if row["object_identifier"] != key || row["status"] != status ||
					detail["error_count"] != float64(11) || detail["manual_sql"] != nil ||
					detail["approval_required"] != nil || row["approval_required"] == true ||
					next == "" || strings.Contains(string(body), "ALTER SUBSCRIPTION") {
					t.Errorf("list=%v unsafe or unhelpful display: %s", list, body)
				}
			}
		})
	}
}

func signalEvidenceGET(t *testing.T, mux *http.ServeMux, id int64,
	status string, list bool) map[string]any {
	t.Helper()
	want := strconv.FormatInt(id, 10)
	path := "/api/v1/findings/" + want + "?database=testdb"
	if list {
		path = "/api/v1/findings?database=testdb&limit=200&category=subscription_errors" +
			"&status=" + status
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); w.Code != 200 || err != nil {
		t.Fatalf("read %s: %d %v %s", path, w.Code, err, w.Body.String())
	}
	if !list {
		return out
	}
	items, _ := out["findings"].([]any)
	for _, v := range items {
		row, _ := v.(map[string]any)
		if row["id"] == want {
			return row
		}
	}
	t.Fatalf("finding %s missing from %s", want, path)
	return nil
}
