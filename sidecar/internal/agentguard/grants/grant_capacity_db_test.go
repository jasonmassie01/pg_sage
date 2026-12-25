package grants

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/agentguard"
	"github.com/pg-sage/sidecar/internal/agentguard/decide"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

func smallGrantPool(t *testing.T, f *fixture, size int32) *pgxpool.Pool {
	t.Helper()
	cfg := f.admin.Config()
	cfg.MaxConns = size
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

func TestGuardGrantReceiptCapacity(t *testing.T) {
	f := newFixture(t)
	f.target.Pool = smallGrantPool(t, f, 2)
	grantAndRevokePair(t, f)
	require.Len(t, f.actions(t, executor.ActionTypeGuardGrant), 2)
	require.Len(t, f.actions(t, executor.ActionTypeGuardRevoke), 2)

	// A target that is also the control needs one more connection for FOR SHARE.
	f.target.Pool = smallGrantPool(t, f, 3)
	f.manager.principals = agentguard.NewStore(f.target.Pool)
	f.exec.WithPrincipalHold(func(ctx context.Context, id string) (func(), error) {
		return decide.HoldActive(ctx, f.target.Pool, id)
	})
	grantAndRevokePair(t, f)
	require.Len(t, f.actions(t, executor.ActionTypeGuardGrant), 4)
	require.Len(t, f.actions(t, executor.ActionTypeGuardRevoke), 4)

	f.target.Pool = smallGrantPool(t, f, 2)
	f.manager.principals = agentguard.NewStore(f.target.Pool)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	res, err := f.manager.Grant(ctx, f.request("id"))
	require.ErrorIs(t, err, agentguard.ErrUnavailable)
	require.NoError(t, ctx.Err())
	require.Zero(t, res.ActionID)
	require.False(t, f.can(t, f.p.BrokerRole(), "id"))
}

// Both grants need a separate receipt before their catalog transaction. Both revokes
// must commit, with USAGE withdrawn only after the final reference goes away.
func grantAndRevokePair(t *testing.T, f *fixture) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	var grants [2]GrantResult
	var errs [2]error
	for i := range grants {
		wg.Go(func() {
			grants[i], errs[i] = f.manager.Grant(ctx, f.request("id"))
		})
	}
	wg.Wait()
	for i, err := range errs {
		require.NoError(t, err)
		require.Positive(t, grants[i].ActionID)
	}
	require.NotEqual(t, grants[0].ActionID, grants[1].ActionID)
	require.True(t, f.can(t, f.p.BrokerRole(), "id"))
	var revokes [2]RevokeResult
	for i, g := range grants {
		id := relationGrant(t, g.Grants).ID
		wg.Go(func() {
			revokes[i], errs[i] = f.manager.Revoke(ctx, RevokeRequest{Target: f.target,
				GrantID: id, Cause: CauseOperator, ApprovedBy: 1})
		})
	}
	wg.Wait()
	for i, err := range errs {
		require.NoError(t, err)
		require.Positive(t, revokes[i].ActionID)
	}
	require.NotEqual(t, revokes[0].ActionID, revokes[1].ActionID)
	require.False(t, f.can(t, f.p.BrokerRole(), "id"))
	require.False(t, f.schemaUsage(t, f.p.BrokerRole()))
}
