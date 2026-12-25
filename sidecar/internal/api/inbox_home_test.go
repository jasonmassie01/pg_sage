package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCLIInboxSharesHomeSentenceOnlyForSelectedScope(t *testing.T) {
	mgr := offlineFleet("shop", "private")
	h := inboxHandler(mgr, mgr, nil, false)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/inbox?database=shop", nil)
	req.Header.Set("X-Sage-Surface", "cli")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var result struct {
		Sentence string `json:"home_sentence"`
		State    string `json:"home_state"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil ||
		result.State != "unreachable" ||
		!strings.Contains(result.Sentence, "shop") || strings.Contains(result.Sentence, "private") {
		t.Fatalf("CLI scoping %d %q", w.Code, result.Sentence)
	}
	req.Header.Del("X-Sage-Surface")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 || strings.Contains(w.Body.String(), "home_sentence") ||
		strings.Contains(w.Body.String(), "home_state") {
		t.Fatal("ordinary inbox changed", w.Code)
	}
}
