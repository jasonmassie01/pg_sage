package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/reach"
)

func TestOutageResponseIsPublicAndNeverBlamesCredentials(t *testing.T) {
	pool := new(pgxpool.Pool)
	watch := new(reach.Probe)
	defer reach.Bind(pool, watch)()
	at := time.Date(2025, 1, 2, 14, 2, 0, 0, time.UTC)
	watch.Observe(at, at, reach.Password)
	watch.Observe(at, at, reach.Password)
	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/v1/reachability", nil)
	SessionAuthMiddleware(pool)(reachabilityHandler(pool)).ServeHTTP(w, req)
	var fields map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &fields); err != nil || len(fields) != 3 ||
		fields["state"] != "unreachable" || fields["since"] != "2025-01-02T14:02:00Z" ||
		fields["retry_in_s"] != 5.0 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(w.Body)
	}
	req = httptest.NewRequest("POST", "/api/v1/auth/login?tz=UTC", nil)
	w = httptest.NewRecorder()
	whenReachable(pool, "", loginHandler(pool)).ServeHTTP(w, req)
	if w.Code != 503 || !strings.Contains(w.Body.String(), "14:02 UTC") ||
		!strings.Contains(w.Body.String(), "own_store_away") {
		t.Fatal(w.Code, w.Body)
	}
}

func TestOutageMemoryNeverPassesAHandlerAndExpires(t *testing.T) {
	now := time.Now().UTC()
	user := auth.User{ID: 10, Role: "viewer", SessionExpires: now.Add(time.Hour)}
	state := reach.Status{Down: true, Since: now}
	memory := new(sessionMemory)
	memory.remember("new", user, now.Add(-14*time.Minute))
	memory.remember("old", user, now.Add(-16*time.Minute))
	for _, tc := range []struct {
		method, path, token string
		want                int
	}{
		{"GET", "home", "new", 200}, {"GET", "auth/me", "new", 200}, {"GET", "users", "new", 503},
		{"GET", "home", "old", 503}, {"GET", "home", "unknown", 503}, {"POST", "cards/do", "new", 503},
		{"POST", "home", "new", 503}, {"GET", "home/../users", "new", 503},
	} {
		r := httptest.NewRequest(tc.method, "/api/v1/"+tc.path, nil)
		w := httptest.NewRecorder()
		memory.reply(w, r, tc.token, state, now)
		if w.Code != tc.want {
			t.Errorf("%#v got %d", tc, w.Code)
		}
		if w.Code == 200 && tc.path == "home" && !strings.Contains(w.Body.String(), "cant_tell") {
			t.Fatal(w.Body)
		}
	}
	r := httptest.NewRequest(http.MethodGet, "/api/v1/home", nil)
	w := httptest.NewRecorder()
	memory.reply(w, r, "new", state, now.Add(time.Hour))
	if w.Code != 401 {
		t.Fatal("expired", w.Code)
	}
	memory.forget("new")
	w = httptest.NewRecorder()
	memory.reply(w, r, "new", state, now)
	if w.Code != 503 {
		t.Fatal("logout", w.Code)
	}
}
