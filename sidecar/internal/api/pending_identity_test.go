package api

import (
	"errors"
	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/config"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPendingSignInAndEmergencyAccess(t *testing.T) {
	f := newAuthzFixture(t, nil, nil)
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Accept", "text/html")
	cfg := &config.OAuthConfig{Provider: "google"}
	id := auth.Identity{Issuer: "https://accounts.google.com", Subject: "unseen",
		Email: "unseen@example.invalid", EmailVerified: true}
	u, err := signInOAuthUser(r, f.pool, cfg, id)
	if u != nil || !errors.Is(err, auth.ErrOAuthWaiting) {
		t.Fatal(u, err)
	}
	rec := httptest.NewRecorder()
	writeOAuthUserError(rec, r, err, auth.LinkIntent{})
	if rec.Code != 302 || rec.Header().Get("Location") != "/#/login?sso_error=waiting" ||
		len(rec.Result().Cookies()) != 0 {
		t.Fatalf("response: %d %v", rec.Code, rec.Header())
	}
	for _, bg := range []config.BreakGlassConfig{{}, {Enabled: true}, {Enabled: true, PasswordHash: "configured"}} {
		rec = httptest.NewRecorder()
		oauthConfigHandler(nil, "google", bg).ServeHTTP(rec, r)
		got := strings.Contains(rec.Body.String(), `"emergency":true`)
		if got != (bg.Enabled && bg.PasswordHash != "") || strings.Contains(rec.Body.String(), "configured") {
			t.Fatalf("emergency reply %s", rec.Body.String())
		}
	}
}
