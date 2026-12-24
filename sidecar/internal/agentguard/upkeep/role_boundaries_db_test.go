package upkeep

import (
	"context"
	"crypto/rand"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/agentguard"
	"github.com/pg-sage/sidecar/internal/crypto"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// This executor denies every action without calling Execute. The manager and
// version checks are real. Both scheduled passes run synchronously here.
type refusalExecutor struct{ requests []policy.ActionRequest }

func (x *refusalExecutor) Apply(_ context.Context, in executor.ActionIntent) (int64, error) {
	x.requests = append(x.requests, in.Request)
	return 0, &executor.WithheldError{
		Decision: executor.ActionPolicyDecision{BlockedReason: "fixture_refusal"}}
}

func (*refusalExecutor) StandingPolicyGate() policy.Gate { return nil }

func TestScheduledRoleChangesRespectVersionAndAuthority(t *testing.T) {
	pool := posturePool(t)
	ctx := t.Context()
	var version int
	err := pool.QueryRow(ctx, "SELECT current_setting('server_version_num')::int").Scan(&version)
	require.NoError(t, err)
	admin := createUser(t, pool, "admin")
	p := newPrincipal(t, pool, admin)
	key := uniqKey()
	registerRoles(t, pool, p, key, agentguard.RoleStatusActive, week+time.Hour)
	original := ensureLogged(t, pool, p, key, admin, 7, week+time.Hour)
	x := &refusalExecutor{}
	db := target(pool, key)
	db.Executor = x
	r := runner(t, pool, guardedManager(t, pool), weekly(), db)

	rotation, err := r.RotateBroker(ctx, Fence{})
	require.NoError(t, err)
	require.Equal(t, 1, rotation.Total())
	require.Empty(t, x.requests)
	retireAgo(t, pool, p, admin, week+time.Hour)
	drop, err := r.DropRetired(ctx, Fence{})
	require.NoError(t, err)
	require.Equal(t, 1, drop.Total())

	if version < 160000 {
		for _, report := range []Report{rotation, drop} {
			o, ok := outcomeFor(report.Skipped, p.ID)
			require.True(t, ok, "%+v", report)
			require.Equal(t, ReasonUnsupported, o.Reason)
			require.Contains(t, o.Detail, agentguard.ErrRoleManagementUnsupported.Error())
			require.Equal(t, key, o.ClusterKey)
			require.Zero(t, o.ActionID)
		}
		require.Empty(t, x.requests)
	} else {
		checkAuthorityRefusals(t, p, rotation, drop, x)
	}
	checkNoRoleChanges(t, pool, p, key, original)
}

func guardedManager(t *testing.T, pool *pgxpool.Pool) *agentguard.RoleManager {
	t.Helper()
	key := make([]byte, 32)
	_, err := rand.Read(key)
	require.NoError(t, err)
	kr, err := crypto.NewKeyring(key)
	require.NoError(t, err)
	m, err := agentguard.NewRoleManager(agentguard.NewStore(pool), kr,
		agentguard.DefaultRoleConfig())
	require.NoError(t, err)
	return m
}

// The package fixture uses a superuser. Self-check rejects it on PG16+.
// Retirement reaches the executor, which explicitly withholds permission.
func checkAuthorityRefusals(t *testing.T, p agentguard.Principal, rotation, drop Report,
	x *refusalExecutor) {
	t.Helper()
	o, ok := outcomeFor(rotation.Failed, p.ID)
	require.True(t, ok, "%+v", rotation)
	require.Equal(t, ReasonError, o.Reason)
	require.Contains(t, o.Detail, agentguard.ErrSelfCheck.Error())
	require.Contains(t, o.Detail, "is superuser")
	require.Zero(t, o.ActionID)
	o, ok = outcomeFor(drop.Withheld, p.ID)
	require.True(t, ok, "%+v", drop)
	require.Equal(t, "fixture_refusal", o.Reason)
	require.Zero(t, o.ActionID)
	require.Len(t, x.requests, 1)
	req := x.requests[0]
	require.Equal(t, JobRetireGrace, req.Evidence["scheduled"])
	require.Equal(t, p.ID, req.Evidence["principal_id"])
	require.Equal(t, []string{"role:" + p.LoginRole(), "role:" + p.BrokerRole()}, req.TargetObjs)
}

func checkNoRoleChanges(t *testing.T, pool *pgxpool.Pool, p agentguard.Principal,
	key string, original int64) {
	t.Helper()
	var intact bool
	err := pool.QueryRow(t.Context(), `SELECT
		EXISTS(SELECT FROM sage.guard_cluster_roles WHERE principal_id=$1 AND cluster_key=$2
			AND status='active' AND rotated_at < now() - interval '7 days')
		AND NOT EXISTS(SELECT FROM sage.action_log WHERE principal_id=$1 AND id<>$3)
		AND NOT EXISTS(SELECT FROM pg_roles WHERE rolname IN ($4, $5))`,
		p.ID, key, original, p.LoginRole(), p.BrokerRole()).Scan(&intact)
	require.NoError(t, err)
	require.True(t, intact, "refusal changed the registry, catalog or action ledger")
}
