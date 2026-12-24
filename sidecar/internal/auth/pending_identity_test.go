package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
)

func verifiedPublic(i int) Identity {
	return Identity{Issuer: "https://accounts.google.com", Subject: fmt.Sprint(i),
		Email: fmt.Sprintf("person%d@example.test", i), EmailVerified: true}
}

func TestAdmissionListsAndIssuerEvidence(t *testing.T) {
	id := verifiedPublic(1)
	c := &config.OAuthConfig{Provider: "google"}
	decision := func(want Decision) {
		t.Helper()
		d, role := DecideNewIdentity(c, id)
		if d != want || (d == allow) != (role == RoleViewer) {
			t.Fatalf("got %q role=%q want %q", d, role, want)
		}
	}
	decision(waiting)
	c.AllowedDomains = []string{"example.test"}
	decision(refuse)
	id.HostedDomain = "ExAMPle.test"
	decision(allow)
	id.HostedDomain = "notexample.test"
	decision(refuse)
	c.AllowedEmails = []string{strings.ToUpper(id.Email)}
	decision(allow)
	c.AllowedEmails = nil
	c.Provider = "github"
	id.Issuer = githubIssuer
	decision(refuse)
	id.Orgs = []string{"team"}
	c.AllowedOrgs = []string{"TEAM"}
	decision(allow)
	c.Provider = "oidc"
	id.Issuer = "https://login.example.test"
	decision(allow)
	c.AllowedDomains = nil
	decision(refuse)
}

func TestTrustIssuerNeverOverridesExplicitUnverified(t *testing.T) {
	c := &config.OAuthConfig{Provider: "entra", IssuerURL: "https://login.microsoftonline.com/our/v2.0",
		TrustIssuerEmail: true}
	p := NewOAuthProvider(c)
	claims := map[string]json.RawMessage{"email": json.RawMessage(`"person@org.test"`)}
	id, err := p.identityFromClaims("123", claims)
	if err != nil || !id.EmailVerified || id.Subject != "123" {
		t.Fatalf("missing claim: %+v %v", id, err)
	}
	for _, v := range []string{"false", "null", `"false"`} {
		claims["email_verified"] = json.RawMessage(v)
		if _, err := p.identityFromClaims("123", claims); !errors.Is(err, ErrOAuthEmailUnverified) {
			t.Fatal(v, err)
		}
	}
	delete(claims, "email_verified")
	c.IssuerURL = "https://login.microsoftonline.com/common/v2.0"
	if _, err := p.identityFromClaims("123", claims); !errors.Is(err, ErrOAuthEmailUnverified) {
		t.Fatal(err)
	}
}

func TestPublicRequestsRequireExplicitDecision(t *testing.T) {
	ctx := t.Context()
	pool := setupPhase2Pool(t)
	cfg := &config.OAuthConfig{Provider: "google", DefaultRole: "admin"}
	id := verifiedPublic(1)
	for range 2 {
		u, err := FindOrCreateOAuthUserWithConfig(ctx, pool, id, cfg)
		if u != nil || !errors.Is(err, ErrOAuthWaiting) {
			t.Fatal(u, err)
		}
	}
	rows, err := ListUsers(ctx, pool)
	if err != nil || len(rows) != 1 || rows[0].PendingSince == nil || rows[0].DisabledAt == nil {
		t.Fatalf("requests=%+v err=%v", rows, err)
	}
	target := rows[0].ID
	if _, err := SetUserDisabled(ctx, pool, target, false); !errors.Is(err, ErrOAuthWaiting) {
		t.Fatal(err)
	}
	if err := ApproveOAuthUser(ctx, pool, target, ""); !errors.Is(err, ErrInvalidRole) {
		t.Fatal(err)
	}
	if err := ApproveOAuthUser(ctx, pool, target, RoleViewer); err != nil {
		t.Fatal(err)
	}
	if err := ApproveOAuthUser(ctx, pool, target, RoleAdmin); !errors.Is(err, ErrNoPending) {
		t.Fatal(err)
	}
	u, err := FindOrCreateOAuthUserWithConfig(ctx, pool, id, cfg)
	if err != nil || u == nil || u.ID != target || u.Role != RoleViewer {
		t.Fatal(u, err)
	}
}

func TestPublicRequestsCapDenialAndExpiry(t *testing.T) {
	ctx := t.Context()
	pool := setupPhase2Pool(t)
	c := &config.OAuthConfig{Provider: "google"}
	var wg sync.WaitGroup
	for i := range 52 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			u, err := FindOrCreateOAuthUserWithConfig(ctx, pool, verifiedPublic(i), c)
			if u != nil || (!errors.Is(err, ErrOAuthWaiting) && !errors.Is(err, ErrOAuthNotOnList)) {
				t.Errorf("request %d: %v", i, err)
			}
		}()
	}
	wg.Wait()
	rows, err := ListUsers(ctx, pool)
	if err != nil || len(rows) != 50 {
		t.Fatalf("got %d: %v", len(rows), err)
	}
	first := rows[0]
	r, err := SetUserDisabled(ctx, pool, first.ID, true)
	if err != nil || !r.Changed {
		t.Fatal(r, err)
	}
	var subject int
	if _, err = fmt.Sscanf(first.Email, "person%d@example.test", &subject); err != nil {
		t.Fatal(err)
	}
	if _, err = FindOrCreateOAuthUserWithConfig(ctx, pool, verifiedPublic(subject), c); !errors.Is(err, ErrUserDisabled) {
		t.Fatal(err)
	}
	_, err = pool.Exec(ctx, "UPDATE sage.users SET pending_since=now()-interval '8 days' "+
		"WHERE pending_since IS NOT NULL")
	if err != nil {
		t.Fatal(err)
	}
	if err = ApproveOAuthUser(ctx, pool, rows[1].ID, RoleViewer); !errors.Is(err, ErrNoPending) {
		t.Fatal(err)
	}
	if err = CleanPendingUsers(ctx, pool); err != nil {
		t.Fatal(err)
	}
	rows, err = ListUsers(ctx, pool)
	if err != nil || len(rows) != 1 || rows[0].ID != first.ID || rows[0].PendingSince != nil {
		t.Fatalf("remaining=%v err=%v", rows, err)
	}
}
