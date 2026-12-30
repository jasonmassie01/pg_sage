package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/specialist"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// A permitted request reaches the directory and finds no investigation backend.
// A forbidden one must stop before even this lookup.
type observedDirectory struct{ calls []string }

func (d *observedDirectory) Backend(database string) (specialist.Backend, bool) {
	d.calls = append(d.calls, database)
	return nil, false
}

func specialistRequest(t *testing.T, f *mcpScopedFixture, src DatabaseGrantSource,
	secret string) (func(string, string) int, *observedDirectory) {
	t.Helper()
	d := &observedDirectory{}
	svc, err := specialist.NewService(specialist.Deps{Directory: d,
		Store: specialist.NewPGStore(f.pool), Limits: specialist.DefaultLimits()})
	require.NoError(t, err)
	handler := specialist.NewHandler(svc, specialist.NewTokenAuthenticator(f.store),
		specialist.HandlerOptions{})
	cfg := config.DefaultConfig()
	cfg.Mode, cfg.API.DatabaseGrants, cfg.Specialist.Enabled = "fleet", true, true
	mgr := grantsFleet("orders", "billing")
	router := newTestRouter(mgr, cfg, f.pool, &ActionDeps{Fleet: mgr}, nil, nil,
		&RuntimeDeps{Specialist: handler, DatabaseGrants: src}, SessionAuthMiddleware(f.pool))
	return func(method, db string) int {
		path := specialist.BasePath + "/databases/" + db +
			"/investigations/11111111-1111-4111-8111-111111111111"
		if method == http.MethodPost {
			path += "/remediations/custodian.0123456789abcdef/request"
		}
		req := httptest.NewRequest(method, path, http.NoBody)
		req.Header.Set("Authorization", "Bearer "+secret)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w.Code
	}, d
}

// AT-AUTH-1. Real owner, token, grant changes, API router and both transports.
func TestAuthorityOwnerGrantsAcrossTransports(t *testing.T) {
	f := newMCPScopedFixture(t, true, nil)
	tok, owner := f.personToken(t, "orders", "billing")
	f.grant(t, owner, "orders", "billing")
	req, d := specialistRequest(t, f, nil, tok.Secret)
	require.Equal(t, "billing,orders", f.listed(t, tok.Secret))
	require.Equal(t, 404, req("GET", "billing"))
	f.revoke(t, owner, "billing")
	require.Equal(t, "orders", f.listed(t, tok.Secret))
	requireToolError(t, f.callTool(t, tok.Secret, "list_facts", `{"database":"billing"}`), -32003)
	require.Equal(t, 403, req("GET", "billing"))
	require.Equal(t, 404, req("GET", "orders"))
	require.Equal(t, 403, req("POST", "orders"), "viewer grant cannot propose")
	requireToolError(t, f.callTool(t, tok.Secret, "propose_fact", proposeFactArgs), -32003)
	_, err := auth.NewDatabaseGrantStore(f.pool).SetGrant(context.Background(), auth.GrantChange{
		ActorID: f.admin, UserID: owner, Database: "orders", Role: auth.RoleOperator})
	require.NoError(t, err)
	require.Equal(t, 404, req("POST", "orders"))
	requireToolOK(t, f.callTool(t, tok.Secret, "propose_fact", proposeFactArgs))
	require.Equal(t, []string{"billing", "orders", "orders"}, d.calls)
	f.revoke(t, owner, "orders")
	require.Equal(t, 404, req("GET", "billing"), "last grant removed restores unscoped role")
	require.Equal(t, 403, req("GET", "search"), "token list still applies")
}

func TestAuthorityGrantFailureStopsSpecialist(t *testing.T) {
	src := &dbAuthzSource{err: errors.New("storage offline")}
	f := newMCPScopedFixture(t, true, src)
	tok, _ := f.personToken(t, "*")
	req, d := specialistRequest(t, f, src, tok.Secret)
	require.Equal(t, 503, req("GET", "orders"))
	require.Equal(t, 503, req("POST", "orders"))
	require.Empty(t, d.calls)
	requireToolError(t, f.callTool(t, tok.Secret, "list_databases", `{}`), -32010)
}

// AT-AUTH-3. Check a secondary target before either pool is resolved.
func TestAuthorityUpgradeBriefChecksSecondaryBeforePools(t *testing.T) {
	calls := 0
	lookup := func(string) (*pgxpool.Pool, error) {
		calls++
		return nil, errors.New("unexpected pool lookup")
	}
	h := upgradeBriefHandler(upgradeBriefDeps{pool: lookup, member: lookup})
	for _, db := range []string{"billing", "unknown"} {
		path := "/api/v1/databases/orders/upgrade-brief?target_database=" + db
		r := httptest.NewRequest("GET", path, nil)
		r.SetPathValue("db", "orders")
		ctx := context.WithValue(r.Context(), visibleDatabasesKey, map[string]bool{"orders": true})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r.WithContext(ctx))
		require.Equal(t, 404, w.Code)
		require.Contains(t, w.Body.String(), "database not found")
	}
	require.Equal(t, 0, calls)
}
