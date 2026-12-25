package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/agentguard"
	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

func releasePool(t *testing.T, label string) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(testdb.CreateDatabase(t, label))
	require.NoError(t, err)
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	require.NoError(t, schema.Bootstrap(t.Context(), pool))
	return pool
}

func releaseHTTP(t *testing.T, users, control *pgxpool.Pool, user *auth.User,
	want int) map[string]any {
	t.Helper()
	cfg := agentguard.DefaultKillConfig()
	cfg.LockTimeout = 300 * time.Millisecond
	sw, err := agentguard.NewSwitch(agentguard.KillDeps{Store: agentguard.NewStore(control),
		Config: cfg, Targets: func(context.Context) ([]agentguard.KillTarget, error) {
			return []agentguard.KillTarget{{Name: "held", DatabaseID: "held", Pool: control}}, nil
		}})
	require.NoError(t, err)
	inject := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
			defer cancel()
			next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, userContextKey, user)))
		})
	}
	h := newTestRouter(nil, config.DefaultConfig(), users, nil, nil, nil,
		&RuntimeDeps{AgentKill: sw}, inject)
	key, _ := releaseReviewRow(t, h, user, "held")
	body := `{"scope":"database","database":"held","reason":"reviewed","review_key":"` + key + `"}`
	return decodeObject(t, callOK(t, h, http.MethodPost, "/api/v1/agents/kill/release", body, want))
}

// The authentication store and the governance control store need not coincide.
// Deliberately plant conflicting users at the same numerical IDs.
func TestAgentKillRoutes_ReleaseUsesAuthoritativePool(t *testing.T) {
	users, control := releasePool(t, "reviewusers"), releasePool(t, "reviewflags")
	a, b, c := tokenRouteUser(t, users, "admin"), tokenRouteUser(t, users, "admin"),
		tokenRouteUser(t, users, "admin")
	for _, u := range []*auth.User{a, b, c} {
		_, err := control.Exec(t.Context(), `INSERT INTO sage.users(id,email,role)
 VALUES ($1,$2,'viewer')`, u.ID, u.Email)
		require.NoError(t, err)
	}
	id := insertDatabaseFreeze(t, control, "held")
	first := releaseHTTP(t, users, control, a, http.StatusAccepted)
	require.Equal(t, true, first["pending"])
	_, err := users.Exec(t.Context(), `UPDATE sage.users SET role='viewer' WHERE id=$1`, a.ID)
	require.NoError(t, err)
	denied := releaseHTTP(t, users, control, a, http.StatusForbidden)
	require.Equal(t, "approval_required", denied["code"])
	next := releaseHTTP(t, users, control, b, http.StatusAccepted)
	require.Equal(t, true, next["pending"])
	require.Equal(t, b.Email, next["requested_by"])
	require.NotEqual(t, first["request_id"], next["request_id"])
	done := releaseHTTP(t, users, control, c, http.StatusAccepted)
	require.Equal(t, true, done["applied"])
	require.Equal(t, next["request_id"], done["request_id"])
	var by string
	err = control.QueryRow(t.Context(), `SELECT cleared_by FROM sage.guard_freezes
 WHERE id=$1 AND cleared_at IS NOT NULL`, id).Scan(&by)
	require.NoError(t, err)
	require.Equal(t, c.Email, by)
}

func TestAgentKillRoutes_ReleaseOneConnectionAndRecycledID(t *testing.T) {
	users := releasePool(t, "reviewshared")
	a, b := tokenRouteUser(t, users, "admin"), tokenRouteUser(t, users, "admin")
	insertDatabaseFreeze(t, users, "held")
	first := releaseHTTP(t, users, users, a, http.StatusAccepted)
	require.Equal(t, true, first["pending"])
	stale := *b
	stale.Email = a.Email
	denied := releaseHTTP(t, users, users, &stale, http.StatusForbidden)
	require.Equal(t, "approval_required", denied["code"])
	done := releaseHTTP(t, users, users, b, http.StatusAccepted)
	require.Equal(t, true, done["applied"])
	require.Equal(t, first["request_id"], done["request_id"])
}
