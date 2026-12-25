package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/auth"
)

// Simulate earlier failures in the in-memory counters. All subsequent form
// submissions are direct handler calls on this isolated PostgreSQL fixture.
func TestSignInBrowserBudgets(t *testing.T) {
	freshLoginLimiters(t)
	f := newAuthzFixture(t, nil, nil)
	_, email := f.createUser(t, "office", auth.RoleViewer)
	browser := fixtureBrowser(t, f, email)
	for i := 0; i < 50; i++ {
		ip := fmt.Sprintf("192.0.2.%d", 1+i/5)
		a := newLoginAttempt(ip, email)
		if !a.reserve("") {
			t.Fatalf("refused synthetic reservation %d of 50", i+1)
		}
	}
	if n := len(loginAddressBudget.attempts[email]); n != 50 {
		t.Fatalf("address budget = %d", n)
	}
	expectThrottled(t, submitFixtureLogin(f, email, fixturePassword, nil).Result())
	invalid := &http.Cookie{Name: browser.Name, Value: "malformed"}
	expectThrottled(t, submitFixtureLogin(f, email, fixturePassword, invalid).Result())
	for i := 0; i < 5; i++ {
		if a := newLoginAttempt("192.0.2.1", email); a.reserve("") {
			t.Fatal("unknown browser was admitted")
		}
	}
	rec := submitFixtureLogin(f, email, fixturePassword, browser)
	if rec.Code != 200 || len(rec.Result().Cookies()) != 2 {
		t.Fatalf("known browser could not sign in: %d", rec.Code)
	}
	browser = rec.Result().Cookies()[1]
	if n := len(loginAddressBudget.attempts[email]); n != 50 {
		t.Fatalf("lost unrelated failures: %d", n)
	}
	rec = submitFixtureLogin(f, email, "wrong", browser)
	if rec.Code != 401 {
		t.Fatalf("known client did not require the password: %d", rec.Code)
	}
	for i := 1; i < 5; i++ {
		a := newLoginAttempt("192.0.2.11", email)
		if !a.reserve(auth.HashSessionToken(browser.Value)) {
			t.Fatalf("known budget refused %d", i)
		}
	}
	expectThrottled(t, submitFixtureLogin(f, email, fixturePassword, browser).Result())
}

func expectThrottled(t *testing.T, r *http.Response) {
	t.Helper()
	defer r.Body.Close()
	var p struct {
		Code, Error, Fix string
		Retry            int `json:"retry_after"`
	}
	if json.NewDecoder(r.Body).Decode(&p) != nil || r.StatusCode != 429 ||
		p.Code != "too_many_tries" ||
		p.Retry < 1 || p.Retry > 900 || r.Header.Get("Retry-After") != strconv.Itoa(p.Retry) ||
		p.Fix == "" || p.Error != "There were too many tries to sign in." {
		t.Fatalf("expected a timed refusal, got %d, %s, %d", r.StatusCode, p.Code, p.Retry)
	}
}

func TestSignInPasswordChangeSeparateSession(t *testing.T) {
	freshLoginLimiters(t)
	f := passwordFixture(t)
	email := f.login(t, auth.RoleViewer)
	for i := 0; i < 5; i++ {
		a := newLoginAttempt("127.0.0.1", email)
		if !a.reserve("") {
			t.Fatalf("setup failed at reservation %d", i)
		}
	}
	status, _ := f.request(t, http.MethodPut, "/api/v1/auth/password",
		pwChangeBody(pwFixture, "long-enough-new-pw"))
	if status != 200 {
		t.Fatalf("login budget interfered with password change: %d", status)
	}
}

func TestSignInAttemptConcurrency(t *testing.T) {
	freshLoginLimiters(t)
	const email = "test@fixture.invalid"
	var wg sync.WaitGroup
	var accepted atomic.Int32
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a := newLoginAttempt("192.0.2.10", email)
			if a.reserve("") {
				accepted.Add(1)
			}
		}()
	}
	wg.Wait()
	if n := accepted.Load(); n != 5 || len(loginFailureBudget.attempts["192.0.2.10"]) != 5 ||
		len(loginAddressBudget.attempts[email]) != 5 {
		t.Fatalf("concurrent reservations = %d, expected 5 across all limits", n)
	}
	a := newLoginAttempt("192.0.2.15", email)
	if !a.reserve("") {
		t.Fatal("second client has its own budget")
	}
	b := newLoginAttempt("192.0.2.15", email)
	if !b.reserve("") {
		t.Fatal("second reservation failed")
	}
	a.refund()
	if got := loginFailureBudget.attempts["192.0.2.15"]; len(got) != 1 || got[0] != b.slots[0].when {
		t.Fatal("out-of-order refund removed a different request")
	}
	b.refund()
	if len(loginFailureBudget.attempts["192.0.2.15"]) != 0 ||
		len(loginAddressBudget.attempts[email]) != 5 {
		t.Fatal("budget was not restored")
	}
}

func TestSignInSlidingRetry(t *testing.T) {
	l := newTestLimiter()
	now := time.Now()
	key := "fixture"
	for i := 0; i < 5; i++ {
		l.attempts[key] = append(l.attempts[key], now.Add(-loginWindow+17*time.Second))
	}
	_, wait := l.reserveSlot(key)
	if wait < 15*time.Second || wait > 17*time.Second {
		t.Fatalf("retry delay=%s", wait)
	}
	l.attempts[key][0] = now.Add(-loginWindow)
	if !l.reserve(key) {
		t.Fatal("an attempt on the window edge should have expired")
	}
}
