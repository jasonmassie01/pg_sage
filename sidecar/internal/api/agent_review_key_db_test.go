package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/agentguard"
	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

func releaseReviewRow(t *testing.T, mux http.Handler, user *auth.User,
	target string) (string, bool) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/agents/freezes", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, withUser(req, user))
	require.Equal(t, http.StatusOK, rec.Code)
	var rows struct {
		Items []struct {
			Target    string `json:"target"`
			ReviewKey string `json:"review_key"`
			Pending   any    `json:"pending_release"`
		} `json:"freezes"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &rows))
	for _, f := range rows.Items {
		if f.Target != target {
			continue
		}
		require.True(t, regexp.MustCompile("^[a-f0-9]{64}$").MatchString(f.ReviewKey))
		require.Contains(t, rec.Header().Get("Cache-Control"), "no-store")
		return f.ReviewKey, f.Pending != nil
	}
	t.Fatalf("missing freeze for %q", target)
	return "", false
}

type releaseReviewFixture struct {
	mux    *http.ServeMux
	pool   *pgxpool.Pool
	member *string
	a, b   *auth.User
}

func newReleaseReview(t *testing.T, single bool) releaseReviewFixture {
	t.Helper()
	pool := releasePool(t, "reviewversion")
	a, b := tokenRouteUser(t, pool, "admin"), tokenRouteUser(t, pool, "admin")
	cfg := agentguard.DefaultKillConfig()
	cfg.SingleOperatorMode = single
	id := "first registration"
	sw, err := agentguard.NewSwitch(agentguard.KillDeps{Store: agentguard.NewStore(pool),
		Config: cfg, Targets: func(context.Context) ([]agentguard.KillTarget, error) {
			return []agentguard.KillTarget{{Name: "orders", DatabaseID: id, Pool: pool},
				{Name: "billing", DatabaseID: "unchanged", Pool: pool}}, nil
		}})
	require.NoError(t, err)
	insertDatabaseFreeze(t, pool, "orders")
	insertDatabaseFreeze(t, pool, "billing")
	mux := http.NewServeMux()
	registerAgentKillRoutes(mux, sw, pool)
	return releaseReviewFixture{mux, pool, &id, a, b}
}

func (f releaseReviewFixture) post(t *testing.T, u *auth.User, key string,
	want int) map[string]any {
	t.Helper()
	body := map[string]any{"scope": "database", "database": "orders", "reason": "verified"}
	if key != "" {
		body["review_key"] = key
	}
	code, res := doJSON(t, f.mux, u, http.MethodPost, releaseReviewPath, body)
	require.Equal(t, want, code)
	if want == http.StatusConflict {
		require.Equal(t, "review_changed", res["code"])
		require.Contains(t, res["error"], "Refresh")
	}
	return res
}

func (f releaseReviewFixture) state(t *testing.T, open, votes int) {
	t.Helper()
	var held, requests int
	err := f.pool.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM sage.guard_freezes
 WHERE cleared_at IS NULL), (SELECT count(*) FROM sage.guard_unfreeze_requests)`).
		Scan(&held, &requests)
	require.NoError(t, err)
	require.Equal(t, open, held)
	require.Equal(t, votes, requests)
}

func TestAgentKillRoutes_ReviewVersionRechecksAliasAndQuorum(t *testing.T) {
	f := newReleaseReview(t, false)
	initial, pending := releaseReviewRow(t, f.mux, f.a, "orders")
	require.False(t, pending)
	sibling, _ := releaseReviewRow(t, f.mux, f.a, "billing")
	f.post(t, f.a, sibling, http.StatusConflict)
	f.post(t, f.a, "", http.StatusConflict)
	f.state(t, 2, 0)
	first := f.post(t, f.a, initial, http.StatusAccepted)
	require.Equal(t, true, first["pending"])
	f.post(t, f.b, initial, http.StatusConflict)
	second, pending := releaseReviewRow(t, f.mux, f.b, "orders")
	require.True(t, pending)
	require.NotEqual(t, initial, second)
	*f.member = "new registration"
	f.post(t, f.b, second, http.StatusConflict)
	f.state(t, 2, 1)
	replacement, pending := releaseReviewRow(t, f.mux, f.b, "orders")
	require.False(t, pending)
	require.NotEqual(t, second, replacement)
	next := f.post(t, f.b, replacement, http.StatusAccepted)
	require.Equal(t, true, next["pending"])
	require.NotEqual(t, first["request_id"], next["request_id"])
	f.post(t, f.a, replacement, http.StatusConflict)
	fresh, pending := releaseReviewRow(t, f.mux, f.a, "orders")
	require.True(t, pending)
	done := f.post(t, f.a, fresh, http.StatusAccepted)
	require.Equal(t, true, done["applied"])
	require.Equal(t, next["request_id"], done["request_id"])
	f.state(t, 1, 2)
	unchanged, _ := releaseReviewRow(t, f.mux, f.b, "billing")
	require.Equal(t, sibling, unchanged)
}

func TestAgentKillRoutes_ReviewVersionSingleAdminAndRepeatedFreeze(t *testing.T) {
	f := newReleaseReview(t, true)
	key, _ := releaseReviewRow(t, f.mux, f.a, "orders")
	f.post(t, f.a, "", http.StatusConflict)
	_, err := f.pool.Exec(t.Context(), `UPDATE sage.guard_freezes SET reason=reason
 WHERE target='orders'`)
	require.NoError(t, err)
	f.post(t, f.a, key, http.StatusConflict)
	f.state(t, 2, 0)
	fresh, _ := releaseReviewRow(t, f.mux, f.a, "orders")
	require.NotEqual(t, key, fresh)
	done := f.post(t, f.a, fresh, http.StatusAccepted)
	require.Equal(t, true, done["applied"])
	require.Equal(t, true, done["single_operator"])
	insertDatabaseFreeze(t, f.pool, "orders")
	f.post(t, f.b, fresh, http.StatusConflict)
	f.state(t, 2, 0)
}

func TestAgentFreezesRoute_TargetedReadNeverWidens(t *testing.T) {
	f := newReleaseReview(t, false)
	_, err := f.pool.Exec(t.Context(), `INSERT INTO sage.guard_freezes
 (scope,target,reason,set_by) SELECT 'database','row-'||n,'test','fixture'
 FROM generate_series(1,205) n`)
	require.NoError(t, err)
	_, err = f.pool.Exec(t.Context(), `INSERT INTO sage.guard_freezes(scope,target,reason,set_by)
 VALUES('principal',$1,'review','fixture')`, killTestPID)
	require.NoError(t, err)
	get := func(query string, want int) map[string]any {
		t.Helper()
		status, body := doJSON(t, f.mux, f.a, http.MethodGet, freezesPath+query, nil)
		require.Equal(t, want, status)
		return body
	}
	page := get("", http.StatusOK)
	require.Equal(t, true, page["truncated"])
	require.Len(t, page["freezes"], agentguard.MaxListedFreezes)
	for _, tc := range []struct{ scope, target string }{
		{"principal", killTestPID}, {"database", "orders"},
	} {
		out := get("?scope="+tc.scope+"&target="+tc.target, http.StatusOK)
		require.Equal(t, false, out["truncated"])
		require.Len(t, out["freezes"], 1)
		row := out["freezes"].([]any)[0].(map[string]any)
		require.Equal(t, tc.scope, row["scope"])
		require.Equal(t, tc.target, row["target"])
		if tc.scope == "database" {
			require.Len(t, row["review_key"], 64)
		}
	}
	missing := get("?scope=database&target=absent", http.StatusOK)
	require.Empty(t, missing["freezes"])
	for _, query := range []string{"?scope=principal", "?target=orders", "?scope=x&target=abc",
		"?scope=database&target=", "?scope=database&target=a&target=b", "?scope=principal&target=bad",
		"?scope=database&target=%zz", "?scope=principal&scope=database&target=orders"} {
		out := get(query, http.StatusBadRequest)
		require.Equal(t, "invalid_arguments", out["code"])
		require.Nil(t, out["freezes"])
	}
}
