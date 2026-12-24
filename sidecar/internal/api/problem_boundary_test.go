package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestAPIProblemResponses(t *testing.T) {
	mux := http.NewServeMux()
	route(mux, "GET /api/v1/orders", gatePublic, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(503)
		_, _ = fmt.Fprint(w, `{"error":"Cannot reach orders.","code":"db_unavailable","count":2}`)
	}))
	h := problemResponses(mux)
	for _, tc := range []struct {
		method, path, code string
		status             int
	}{
		{"GET", "unknown", "not_found", 404},
		{"POST", "orders", "wrong_method", 405},
		{"GET", "orders", "db_unavailable", 503},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(tc.method, "/api/v1/"+tc.path, nil))
		var out struct {
			Error, Code, Ref, Fix string
			Count                 int
			Retry                 int `json:"retry_after"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Error == "" || out.Fix == "" ||
			len(out.Ref) != 6 || w.Code != tc.status || out.Code != tc.code ||
			w.Result().Header.Get("Content-Type") != "application/json" {
			t.Fatalf("%+v: %v %d %s", tc, err, w.Code, w.Body)
		}
		if tc.status == 405 && !strings.Contains(w.Result().Header.Get("Allow"), "GET") {
			t.Fatal("lost Allow")
		}
		if tc.status == 503 && (out.Count != 2 || out.Retry != 5 || w.Result().Header.Get("Retry-After") != "5") {
			t.Fatalf("missing detail or retry: %+v", out)
		}
	}
}

func TestProblemResponseTruncationAndFlush(t *testing.T) {
	h := problemResponses(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/events":
			_, _ = fmt.Fprint(w, "data: update\n\n")
			w.(http.Flusher).Flush()
		default:
			w.WriteHeader(500)
			_, _ = fmt.Fprint(w, "redacted "+strings.Repeat("internal", 32768))
		}
	}))
	var group sync.WaitGroup
	for i := range 16 {
		group.Add(1)
		go func() {
			defer group.Done()
			stream := i%2 == 0
			path := "/api/v1/other"
			if stream {
				path = "/api/v1/events"
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
			if stream {
				if !w.Flushed || w.Body.String() != "data: update\n\n" {
					t.Errorf("stream %v", w.Flushed)
				}
			} else if w.Code != 500 || !json.Valid(w.Body.Bytes()) || strings.Contains(w.Body.String(), "redacted") {
				t.Errorf("unsafe fallback, %d bytes", w.Body.Len())
			}
		}()
	}
	group.Wait()
}

func TestProblemCodesResolve(t *testing.T) {
	for _, code := range []string{"not_found", "wrong_method", "not_allowed", "setting_retired",
		"content_changed", "choose_database", "too_many_requests", "model_off", "db_starting"} {
		p, ok := problems[code]
		if !ok || p.status < 400 || p.happened == "" || p.fix == "" {
			t.Errorf("missing guidance for %s", code)
		}
	}
}
