package auth

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/config"
)

// The old creation fixtures deliberately use public providers. Authorize
// those signups with an explicit mapping and exercise the provider column.
func mappedSignup(ctx context.Context, pool *pgxpool.Pool, id Identity,
	provider, role string) (*User, error) {
	cfg := mappingConfig(config.UnmappedUsersDefaultRole)
	cfg.Provider, cfg.DefaultRole = provider, role
	return FindOrCreateOAuthUserWithConfig(ctx, pool, id, cfg)
}

func TestSignInIdentityDecision(t *testing.T) {
	for _, issuer := range []string{
		"https://accounts.google.com", "accounts.google.com", "https://GitLab.com/",
		"https://login.microsoftonline.com/common/v2.0",
		"https://login.microsoftonline.com/organizations",
		"https://login.microsoftonline.com/consumers/",
	} {
		cfg := &config.OAuthConfig{Provider: "oidc", IssuerURL: issuer}
		if !PublicIssuerWithoutMapping(cfg) {
			t.Errorf("no startup warning for %s", issuer)
		}
		for _, source := range []string{"", issuer} {
			decision, role := DecideNewIdentity(cfg, Identity{Issuer: source})
			if decision != "refuse" || role != "" {
				t.Errorf("%s without a map = %s, %q", issuer, decision, role)
			}
		}
		cfg.IssuerURL = ""
		if decision, _ := DecideNewIdentity(cfg, Identity{Issuer: issuer}); decision != "refuse" {
			t.Errorf("public identity issuer was overlooked: %s", issuer)
		}
	}
	for _, provider := range []string{"google", "github"} {
		cfg := &config.OAuthConfig{Provider: provider}
		if !PublicIssuerWithoutMapping(cfg) {
			t.Errorf("missing warning for %s", provider)
		}
		if result, role := DecideNewIdentity(cfg, Identity{}); result != "refuse" || role != "" {
			t.Errorf("unmapped %s signup was allowed", provider)
		}
	}
	for _, issuer := range []string{"https://login.example.com", "https://gitlab.com.example.com",
		"https://login.microsoftonline.com/one-tenant/v2.0"} {
		cfg := &config.OAuthConfig{Provider: "oidc", IssuerURL: issuer}
		result, role := DecideNewIdentity(cfg, Identity{Issuer: issuer})
		if PublicIssuerWithoutMapping(cfg) || result != "allow" || role != RoleViewer {
			t.Errorf("own issuer %s = %s, %q", issuer, result, role)
		}
	}
}

func TestSignInIdentityMapping(t *testing.T) {
	cfg := mappingConfig("deny")
	cfg.Provider = "google"
	if PublicIssuerWithoutMapping(cfg) || PublicIssuerWithoutMapping(nil) {
		t.Fatal("mapped or absent provider must not issue an admission warning")
	}
	id := Identity{Groups: []string{"pg-viewers", "pg-operators"}}
	if result, role := DecideNewIdentity(cfg, id); result != "allow" || role != RoleOperator {
		t.Fatalf("decision=%s role=%q", result, role)
	}
	for _, c := range []*config.OAuthConfig{cfg, nil, {DefaultRole: "bad-role"}} {
		if result, role := DecideNewIdentity(c, Identity{}); result != "refuse" || role != "" {
			t.Errorf("unexpected decision=%s role=%q", result, role)
		}
	}
}

func TestSignInRememberNewestClients(t *testing.T) {
	pool := setupOIDCPool(t) // Include the production auth audit schema.
	ctx := t.Context()
	id, err := CreateUser(ctx, pool, "remember@fixture.invalid", "fixture-browser", RoleViewer)
	if err != nil {
		t.Fatal(err)
	}
	var password string
	err = pool.QueryRow(ctx, "SELECT password FROM sage.users WHERE id=$1", id).Scan(&password)
	if err != nil {
		t.Fatal(err)
	}
	var since int64
	err = pool.QueryRow(ctx, "SELECT COALESCE(max(id),0) FROM sage.auth_audit").Scan(&since)
	if err != nil {
		t.Fatal(err)
	}
	saveConcurrentBrowsers(t, pool, id, password)
	assertNewestClients(t, pool, id, password)
	// Eleven concurrent sessions plus two visits. Neither stale nor disabled
	// accounts should generate a success event.
	var n int
	err = pool.QueryRow(ctx, `SELECT count(*) FROM sage.auth_audit
 WHERE id > $1 AND actor_user_id=$2 AND target_user_id=$2 AND event=$3
 AND source_ip='192.0.2.1' AND detail='{"method":"password"}'::jsonb`,
		since, id, AuditLoginSucceeded).Scan(&n)
	if err != nil || n != 13 {
		t.Fatalf("audited sessions = %d, want 13, err=%v", n, err)
	}
}

func assertNewestClients(t *testing.T, pool *pgxpool.Pool, id int, password string) {
	t.Helper()
	ctx := t.Context()
	newest := HashSessionToken("last")
	if _, err := passwordSession(ctx, pool, id, password, newest, "", "192.0.2.1"); err != nil {
		t.Fatal(err)
	}
	var hashes []string
	err := pool.QueryRow(ctx, "SELECT known_clients FROM sage.users WHERE id=$1", id).Scan(&hashes)
	if err != nil || len(hashes) != 10 || hashes[0] != newest {
		t.Fatal("newest ten browsers missing")
	}
	seen := map[string]bool{}
	for _, hash := range hashes {
		if seen[hash] || len(hash) != 64 {
			t.Fatal("duplicate or malformed digest")
		}
		seen[hash] = true
	}
	if _, err := passwordSession(ctx, pool, id, password, newest, newest, "192.0.2.1"); err != nil {
		t.Fatal(err)
	}
	var n int
	err = pool.QueryRow(ctx, `SELECT jsonb_array_length(known_clients)
 FROM sage.users WHERE id=$1`, id).Scan(&n)
	if err != nil || n != 10 {
		t.Fatal("return visit evicted another browser")
	}
	_, err = passwordSession(ctx, pool, id, "stale", newest, "", "192.0.2.1")
	if !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("password changed after check: %v", err)
	}
	_, err = pool.Exec(ctx, "UPDATE sage.users SET disabled_at=now() WHERE id=$1", id)
	if err != nil {
		t.Fatal(err)
	}
	_, err = passwordSession(ctx, pool, id, password, newest, "", "192.0.2.1")
	if !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("disabled after password check: %v", err)
	}
}

func saveConcurrentBrowsers(t *testing.T, pool *pgxpool.Pool, id int, password string) {
	t.Helper()
	ctx := t.Context()
	var wg sync.WaitGroup
	for i := 0; i < 11; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			client := HashSessionToken(fmt.Sprint(i))
			_, err := passwordSession(ctx, pool, id, password, client, "", "192.0.2.1")
			if err != nil {
				t.Errorf("save browser %d: %v", i, err)
			}
		}(i)
	}
	wg.Wait()
}
