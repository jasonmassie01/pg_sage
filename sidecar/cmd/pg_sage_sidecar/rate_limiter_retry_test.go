package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

const sharedClient = "192.0.2.11:2010"

func limitReply(h http.Handler, remote, forwarded string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
	r.RemoteAddr = remote
	if forwarded != "" {
		r.Header.Set("X-Forwarded-For", forwarded)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func limitOK(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusNoContent)
}

func checkLimitReply(t *testing.T, w *httptest.ResponseRecorder, seconds string) {
	t.Helper()
	want := http.StatusTooManyRequests
	if seconds == "" {
		want = http.StatusNoContent
		if w.Body.Len() != 0 {
			t.Fatalf("unexpected body: %s", w.Body)
		}
	} else {
		var body struct {
			Error, Code, Fix, Ref string
			Retry                 int `json:"retry_after"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Code != "too_many_requests" ||
			body.Error == "" || body.Fix == "" || len(body.Ref) != 6 || strconv.Itoa(body.Retry) != seconds ||
			w.Result().Header.Get("Content-Type") != "application/json" {
			t.Fatalf("bad rate limit problem %s: %v", w.Body, err)
		}
	}
	got := w.Result().Header.Values("Retry-After")
	ok := len(got) == 0 && seconds == "" || len(got) == 1 && got[0] == seconds
	if !ok || w.Code != want {
		t.Fatalf("got %d delay %v, want %d delay %q", w.Code, got, want, seconds)
	}
}

func TestRateRetryDefaultAndExplicit(t *testing.T) {
	for _, tc := range []struct{ limit, allowed int }{{0, 600}, {-1, 600}, {60, 60}} {
		t.Run(strconv.Itoa(tc.limit), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rl := NewRateLimiter(tc.limit)
				defer rl.Stop()
				h := rateLimitMiddleware(rl, http.HandlerFunc(limitOK))
				for range tc.allowed {
					checkLimitReply(t, limitReply(h, sharedClient, ""), "")
				}
				checkLimitReply(t, limitReply(h, sharedClient, ""), "60")
				checkLimitReply(t, limitReply(h, "192.0.2.11:3900", ""), "60")
				checkLimitReply(t, limitReply(h, "192.0.2.12:3900", ""), "")
			})
		})
	}
}

func TestRateRetryOldestWindowAndExactBoundary(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rl := NewRateLimiter(2)
		defer rl.Stop()
		h := rateLimitMiddleware(rl, http.HandlerFunc(limitOK))
		request := func(after time.Duration, seconds string) {
			t.Helper()
			time.Sleep(after)
			checkLimitReply(t, limitReply(h, sharedClient, ""), seconds)
		}
		request(0, "")
		request(9*time.Second, "")
		request(0, "51")
		request(49*time.Second+time.Nanosecond, "2")
		request(time.Second-2*time.Nanosecond, "2")
		request(time.Nanosecond, "1")
		request(time.Second, "1")
		request(time.Nanosecond, "")
		request(0, "9")
		request(9*time.Second, "")
		request(0, "51")
	})
}

func TestRateRetryFutureTimestampIsBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rl := NewRateLimiter(1)
		defer rl.Stop()
		rl.mu.Lock()
		rl.windows["192.0.2.11"] = []time.Time{time.Now().Add(2 * time.Hour)}
		rl.mu.Unlock()
		h := rateLimitMiddleware(rl, http.HandlerFunc(limitOK))
		checkLimitReply(t, limitReply(h, sharedClient, ""), "60")
	})
}

func TestRateRetrySharedAddressAndTrustedProxy(t *testing.T) {
	t.Cleanup(snapshotTrustedProxyNets())
	setTrustedProxies([]string{"192.0.2.99"})
	resetUntrustedXFFWarning(t)
	synctest.Test(t, func(t *testing.T) {
		rl := NewRateLimiter(1)
		defer rl.Stop()
		h := rateLimitMiddleware(rl, http.HandlerFunc(limitOK))
		checkLimitReply(t, limitReply(h, sharedClient, "203.0.113.1"), "")
		checkLimitReply(t, limitReply(h, sharedClient, "203.0.113.2"), "60")
		const peer = "192.0.2.99:443"
		checkLimitReply(t, limitReply(h, peer, "203.0.113.1"), "")
		checkLimitReply(t, limitReply(h, peer, "203.0.113.8, 203.0.113.1"), "60")
		checkLimitReply(t, limitReply(h, peer, "203.0.113.2"), "")
		checkLimitReply(t, limitReply(h, peer, "203.0.113.3, bad"), "")
		checkLimitReply(t, limitReply(h, peer, "203.0.113.4, bad"), "60")
		checkLimitReply(t, limitReply(h, "[2001:db8::1]:8090", ""), "")
		checkLimitReply(t, limitReply(h, "[2001:db8::2]:8091", ""), "60")
		checkLimitReply(t, limitReply(h, "[2001:db8:0:1::2]:8091", ""), "")
	})
}

func TestRateRetryConcurrentAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rl := NewRateLimiter(60)
		defer rl.Stop()
		h := rateLimitMiddleware(rl, http.HandlerFunc(limitOK))
		results := make(chan *httptest.ResponseRecorder, 120)
		for range cap(results) {
			go func() { results <- limitReply(h, sharedClient, "") }()
		}
		allowed := 0
		for range cap(results) {
			w := <-results
			if w.Code == http.StatusNoContent {
				allowed++
				checkLimitReply(t, w, "")
			} else {
				checkLimitReply(t, w, "60")
			}
		}
		if allowed != 60 {
			t.Fatalf("admitted %d of 120 concurrent requests, want 60", allowed)
		}
		time.Sleep(time.Minute + time.Nanosecond)
		checkLimitReply(t, limitReply(h, sharedClient, ""), "")
	})
}

func TestRateRetryAppIdentityAndMissingHeader(t *testing.T) {
	cfg := rateLimitAppConfig(t)
	synctest.Test(t, func(t *testing.T) {
		rl := NewRateLimiter(1)
		defer rl.Stop()
		h := databricksAppRateLimitMiddleware(rl, cfg, http.HandlerFunc(limitOK))
		checkLimitReply(t, rateLimitAppRequest(h, "one@databricks.com"), "")
		checkLimitReply(t, rateLimitAppRequest(h, "one@databricks.com"), "60")
		checkLimitReply(t, rateLimitAppRequest(h, "two@databricks.com"), "")
		checkLimitReply(t, rateLimitAppRequest(h), "")
		checkLimitReply(t, rateLimitAppRequest(h, "bad"), "60")
		checkLimitReply(t, rateLimitAppRequest(h, "three@example.com"), "60")
	})
}

func TestRateRetryPreservesDownstream429(t *testing.T) {
	for _, delay := range []string{"", "105"} {
		next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if delay != "" {
				w.Header().Set("Retry-After", delay)
			}
			http.Error(w, "downstream limit", http.StatusTooManyRequests)
		})
		rl := NewRateLimiter(1)
		t.Cleanup(rl.Stop)
		for _, limiter := range []*RateLimiter{nil, rl} {
			w := limitReply(rateLimitMiddleware(limiter, next), sharedClient, "")
			if w.Code != http.StatusTooManyRequests || w.Body.String() != "downstream limit\n" ||
				w.Result().Header.Get("Retry-After") != delay {
				t.Fatalf("downstream 429 changed for delay %q", delay)
			}
		}
	}
}

func TestRateRetryBeforeAuthentication(t *testing.T) {
	cfg := testConfig()
	rl := NewRateLimiter(1)
	t.Cleanup(rl.Stop)
	result := testWireRouter(WireParams{Cfg: cfg, FleetMgr: testFleetMgr(cfg), RateLimiter: rl})
	if !rl.Allow("192.0.2.11") {
		t.Fatal("could not reserve the first request")
	}
	w := limitReply(result.Handler, sharedClient, "")
	raw := w.Result().Header.Get("Retry-After")
	seconds, err := strconv.Atoi(raw)
	if err != nil || seconds < 1 || seconds > 60 {
		t.Fatalf("unexpected shared retry delay %q on %d", raw, w.Code)
	}
	checkLimitReply(t, w, strconv.Itoa(seconds))
}

// Replay a synthetic dashboard mix through the limiter selected by wireRouter.
// The stub counts dispatches. No request is sent to a live database or network.
func TestRateRetryTwoOperatorsShareDefault(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rl := NewRateLimiter(0)
		defer rl.Stop()
		var writes atomic.Int32
		h := apiRateLimit(WireParams{RateLimiter: rl})(http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					writes.Add(1)
				}
				w.WriteHeader(http.StatusNoContent)
			}))
		send := func(addr, method, route string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(method, "/api/v1/"+route, nil)
			req.RemoteAddr = addr
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			return w
		}
		const perUser = dashboardCallsPerPage * dashboardPagesPerMin
		mix := []string{"fleet/findings", "fleet/health", "databases"}
		results := make(chan *httptest.ResponseRecorder, perUser*2)
		for _, addr := range []string{sharedClient, "192.0.2.11:3100"} {
			go func() {
				for i := range perUser {
					results <- send(addr, http.MethodGet, mix[i%len(mix)])
				}
			}()
		}
		for range cap(results) {
			checkLimitReply(t, <-results, "")
		}
		checkLimitReply(t, send(sharedClient, http.MethodGet, "status"), "60")
		checkLimitReply(t, send(sharedClient, http.MethodPost, "actions/1/approve"), "60")
		time.Sleep(time.Minute + time.Nanosecond)
		checkLimitReply(t, send(sharedClient, http.MethodGet, "status"), "")
		if writes.Load() != 0 {
			t.Fatal("a refused write reached the handler")
		}
	})
}
