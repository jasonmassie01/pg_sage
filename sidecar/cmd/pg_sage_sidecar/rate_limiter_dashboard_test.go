package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
)

// One dashboard page load issues up to 15 API requests (measured on the
// 2.7.0 RC8 demo: header, inbox count, trust, events and the page's own
// reads). A person clicking through 20 pages in a minute must not see
// HTTP 429 from the default limiter.
const (
	dashboardCallsPerPage = 15
	dashboardPagesPerMin  = 20
)

func dashboardRequest(h http.Handler) int {
	r := httptest.NewRequest(http.MethodGet, "/api/v1/databases", nil)
	r.RemoteAddr = "192.0.2.10:5555"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code
}

func TestDefaultRateLimitCarriesADashboardWalkthrough(t *testing.T) {
	rl := NewRateLimiter(0)
	t.Cleanup(rl.Stop)
	h := rateLimitMiddleware(rl, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	burst := dashboardCallsPerPage * dashboardPagesPerMin
	for i := 1; i <= burst; i++ {
		if code := dashboardRequest(h); code != http.StatusNoContent {
			t.Fatalf("request %d of a %d-page minute = %d, want 204 (default limit %d)",
				i, dashboardPagesPerMin, code, config.DefaultRateLimit)
		}
	}
}

func TestDefaultRateLimitStillRefusesAFlood(t *testing.T) {
	rl := NewRateLimiter(0)
	t.Cleanup(rl.Stop)
	h := rateLimitMiddleware(rl, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for i := 1; i <= config.DefaultRateLimit; i++ {
		if code := dashboardRequest(h); code != http.StatusNoContent {
			t.Fatalf("request %d within the default limit = %d, want 204", i, code)
		}
	}
	if code := dashboardRequest(h); code != http.StatusTooManyRequests {
		t.Fatalf("request %d over the default limit = %d, want 429",
			config.DefaultRateLimit+1, code)
	}
	if config.DefaultRateLimit > 1200 {
		t.Fatalf("DefaultRateLimit = %d: above 20 requests a second per address the "+
			"limiter no longer bounds a single client", config.DefaultRateLimit)
	}
}
