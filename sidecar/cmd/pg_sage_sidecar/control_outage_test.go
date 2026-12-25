package main

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/reach"
)

func TestPublicReachDuringBootstrap(t *testing.T) {
	h := new(startingHandler)
	now := time.Date(2026, 1, 1, 14, 2, 0, 0, time.UTC)
	for _, tc := range []struct {
		away         bool
		method, path string
		code         int
		want         string
	}{
		{false, "GET", "/api/v1/reachability", 200, "starting"},
		{true, "GET", "/api/v1/reachability", 200, "unreachable"},
		{true, "POST", "/api/v1/auth/login", 503, "Your password was not checked."},
		{true, "POST", "/api/v1/reachability", 503, "starting"},
	} {
		if tc.away {
			h.away.Store(&now)
			h.waiting.Store(true)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.want) ||
			strings.Contains(w.Body.String(), "password=") {
			t.Fatalf("%+v: %d %s", tc, w.Code, w.Body.String())
		}
	}
}
func TestControlOutageDoesNotBlameTheApplication(t *testing.T) {
	stamp := time.Now().UTC()
	event := reachEvent(controlAlias, reach.Status{Since: stamp, Cause: reach.Refused, Down: true, Open: true})
	if !strings.Contains(event.Subject, "logins") || strings.Contains(event.Subject, "app may be down") ||
		strings.Contains(event.Subject, controlAlias) {
		t.Fatal(event)
	}
	for cause, want := range map[reach.Cause]string{
		reach.Password: "cannot_sign_in", reach.Permission: "cannot_sign_in",
		reach.Refused: "database_unreachable", reach.Full: "connections_full"} {
		s := reach.Status{Since: stamp, Cause: cause, Down: true, Open: true}
		if got := reachEvent("shop", s); got.Data["signal"] != want {
			t.Fatal(got)
		}
	}
}
