package api

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/config"
)

// No network calls to a provider. These are verified fixture identities.
func TestSignInNewPublicAccount(t *testing.T) {
	f := newAuthzFixture(t, nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oauth/callback", nil)
	req.Header.Set("Accept", "text/html")
	cfg := &config.OAuthConfig{Provider: "google", AllowedDomains: []string{"staff.invalid"}}
	id := auth.Identity{Issuer: "https://accounts.google.com", Subject: "new",
		Email: "new-signin@fixture.invalid", EmailVerified: true}
	u, err := signInOAuthUser(req, f.pool, cfg, id)
	if err == nil || u != nil {
		t.Fatal("an unapproved new public identity obtained an account")
	}
	rec := httptest.NewRecorder()
	writeOAuthUserError(rec, req, err, auth.LinkIntent{})
	if rec.Code != 302 || rec.Header().Get("Location") != "/#/login?sso_error=not_on_list" ||
		len(rec.Result().Cookies()) != 0 {
		t.Fatal("refusal must redirect without a session")
	}
	_, lookupErr := auth.UserIDByEmail(t.Context(), f.pool, id.Email)
	if !errors.Is(lookupErr, auth.ErrUserNotFound) {
		t.Fatalf("new account unexpectedly persisted or store failed: %v", lookupErr)
	}
	_, id.Email = f.createUser(t, "needs-link", auth.RoleViewer)
	if _, err := signInOAuthUser(req, f.pool, cfg, id); !errors.Is(err, auth.ErrOAuthLinkRequired) {
		t.Fatalf("existing password account should require linking, got %v", err)
	}
}

func TestSignInPublicUpgradeAndPrivateDefault(t *testing.T) {
	f := newAuthzFixture(t, nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	cfg := &config.OAuthConfig{Provider: "google"}
	for i := 1; i <= 3; i++ {
		id := auth.Identity{Issuer: "https://accounts.google.com", Subject: strconv.Itoa(i),
			Email: fmt.Sprintf("legacy-google-%d@fixture.invalid", i), EmailVerified: true}
		var userID int
		err := f.pool.QueryRow(t.Context(), `INSERT INTO sage.users
 (email,role,oauth_provider,oauth_issuer,oauth_subject)
 VALUES ($1,'viewer','google',$2,$3) RETURNING id`, id.Email, id.Issuer, id.Subject).Scan(&userID)
		if err != nil {
			t.Fatal(err)
		}
		u, err := signInOAuthUser(req, f.pool, cfg, id)
		if err != nil || u == nil || u.ID != userID || u.Role != auth.RoleViewer {
			t.Fatalf("legacy account %d failed: %v", i, err)
		}
	}
	cfg.Provider = "oidc"
	id := auth.Identity{Issuer: "https://login.example.com", Subject: "new",
		Email: "new-private@fixture.invalid", EmailVerified: true}
	u, err := signInOAuthUser(req, f.pool, cfg, id)
	if err != nil || u == nil || u.Role != auth.RoleViewer || u.ID <= 0 {
		t.Fatalf("private issuer did not provision viewer: %v", err)
	}
}

func TestSignInDashboardProtection(t *testing.T) {
	h, err := newStaticHandler(fstest.MapFS{
		"index.html":    {Data: []byte("<html></html>")},
		"assets/app.js": {Data: []byte("void 0")},
	})
	if err != nil {
		t.Fatal(err)
	}
	const csp = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'none'; " +
		"form-action 'self'; frame-ancestors 'none'"
	for path, status := range map[string]int{"/": 200, "/assets/app.js": 200, "/missing.png": 404} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != status {
			t.Fatalf("%s = %d want %d", path, rec.Code, status)
		}
		for name, want := range map[string]string{"Content-Security-Policy": csp,
			"X-Content-Type-Options": "nosniff", "X-Frame-Options": "DENY",
			"Referrer-Policy": "strict-origin-when-cross-origin"} {
			if got := rec.Header().Get(name); got != want {
				t.Errorf("%s %s = %q, want %q", path, name, got, want)
			}
		}
	}
}

func submitFixtureLogin(f *linkFixture, email, pw string,
	known *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "https://example.invalid/api/v1/auth/login",
		strings.NewReader(loginBody(email, pw)))
	if known != nil {
		req.AddCookie(known)
	}
	rec := httptest.NewRecorder()
	loginHandler(f.pool)(rec, req)
	return rec
}

func fixtureBrowser(t *testing.T, f *linkFixture, email string) *http.Cookie {
	t.Helper()
	rec := submitFixtureLogin(f, email, fixturePassword, nil)
	cookies := rec.Result().Cookies()
	if rec.Code != 200 || len(cookies) != 2 || cookies[0].Name != "sage_session" {
		t.Fatalf("fixture login status=%d cookies=%d, want session and browser", rec.Code, len(cookies))
	}
	browser := cookies[1]
	b, err := base64.RawURLEncoding.DecodeString(browser.Value)
	if err != nil || len(b) != 32 || browser.Name != "sage_known_client" ||
		!browser.HttpOnly || !browser.Secure || browser.SameSite != http.SameSiteLaxMode ||
		browser.Path != "/" || browser.MaxAge != 90*24*3600 || browser.Value == cookies[0].Value {
		t.Fatal("remembered browser cookie did not have independent 32 byte value and policy")
	}
	return browser
}

func TestSignInBrowserAndSignOut(t *testing.T) {
	freshLoginLimiters(t)
	f := newAuthzFixture(t, nil, nil)
	id, email := f.createUser(t, "browser", auth.RoleViewer)
	browser := fixtureBrowser(t, f, email)
	var hashes []string
	err := f.pool.QueryRow(t.Context(),
		"SELECT known_clients FROM sage.users WHERE id=$1", id).Scan(&hashes)
	if err != nil || len(hashes) != 1 || hashes[0] != auth.HashSessionToken(browser.Value) {
		t.Fatalf("expected only a digest: %v", err)
	}
	n, err := auth.EndUserSessions(t.Context(), f.pool, id, "")
	if err != nil || n != 1 {
		t.Fatalf("ended %d sessions, error %v", n, err)
	}
	err = f.pool.QueryRow(t.Context(),
		"SELECT known_clients FROM sage.users WHERE id=$1", id).Scan(&hashes)
	if err != nil || len(hashes) != 0 {
		t.Fatal("signing out did not forget remembered browsers")
	}
}

func TestSignInSamePasswordProblem(t *testing.T) {
	freshLoginLimiters(t)
	f := newAuthzFixture(t, nil, nil)
	id, email := f.createUser(t, "disabled", auth.RoleViewer)
	_, err := f.pool.Exec(t.Context(), "UPDATE sage.users SET disabled_at=now() WHERE id=$1", id)
	if err != nil {
		t.Fatal(err)
	}
	_, active := f.createUser(t, "active", auth.RoleViewer)
	for _, address := range []string{"none@fixture.invalid", email, active} {
		rec := submitFixtureLogin(f, address, "incorrect", nil)
		var p struct{ Error, Fix, Code, Ref string }
		if json.Unmarshal(rec.Body.Bytes(), &p) != nil || rec.Code != 401 ||
			p.Code != "wrong_password" || p.Error != "That email or password is not right." ||
			p.Fix != "Try again, or ask for a new password." || p.Ref == "" ||
			len(rec.Result().Cookies()) != 0 {
			t.Errorf("expected identical wrong_password response, saw status=%d code=%s", rec.Code, p.Code)
		}
	}
}
