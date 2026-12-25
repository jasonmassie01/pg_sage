package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"testing"
)

// AT-UI-1. The same JSON is consumed by the dashboard test. CI may also
// pipe PLAN_WIRE directly into SAGE_TEST_PLAN_WIRE to test the exact bytes.
// The fixture has no mutable domain data. Concurrent requests are read-only.
func TestPlanWireUnavailable(t *testing.T) {
	mux := outcomesMux(offlineFleet("orders"), nil)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, withUser(r, testViewerUser()))
	}))
	defer s.Close()
	res, err := s.Client().Get(s.URL + "/api/v1/outcomes?database=orders&plan_id=7")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 8192))
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("plan ledger %d: %s %v", res.StatusCode, raw, err)
	}
	fixture, err := os.ReadFile("../../web/src/test/planLedgerUnavailable.json")
	if err != nil {
		t.Fatal(err)
	}
	var want, got map[string]any
	if json.Unmarshal(fixture, &want) != nil || json.Unmarshal(raw, &got) != nil ||
		!reflect.DeepEqual(want, got) {
		t.Fatalf("plan ledger wire drifted: %s", raw)
	}
	t.Logf("PLAN_WIRE=%s", raw)
}
