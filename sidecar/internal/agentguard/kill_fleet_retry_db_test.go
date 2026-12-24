package agentguard

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// Exercise only the control transaction in a private database. No cluster roles or
// sessions outside the two test principals are targeted by this fleet mark.
func TestFleetFreezeRetryRetainsCommittedPrincipals(t *testing.T) {
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, testdb.CreateDatabase(t, "fleet_retry"))
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	require.NoError(t, schema.Bootstrap(ctx, pool))
	store := NewStore(pool)
	sponsor := createUser(t, pool, "admin")
	a, b := newPrincipal(t, store, &sponsor), newPrincipal(t, store, &sponsor)
	f := &killFixture{roleFixture: &roleFixture{super: pool, store: store}}
	first, second := f.agentToken(t, a).ID, f.agentToken(t, b).ID
	sw := &Switch{store: store, cfg: DefaultKillConfig()}
	sw.cfg.LockTimeout = 100 * time.Millisecond
	k := killScope{actionType: "guard_kill", scope: KillScopeAll, all: true,
		actor: "admin", reason: "retry"}
	rep := KillReport{}
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	var n int
	require.NoError(t, tx.QueryRow(ctx, holdSQL, a.ID).Scan(&n))
	require.Equal(t, 1, n)
	require.True(t, isLockTimeout(sw.applyFreeze(ctx, &k, &rep)))
	require.Empty(t, k.ids)
	require.False(t, f.tokenRevoked(t, first))
	require.False(t, f.tokenRevoked(t, second))
	require.NoError(t, tx.Rollback(ctx))
	require.NoError(t, sw.applyFreeze(ctx, &k, &rep))
	want := []string{a.ID, b.ID}
	slices.Sort(want)
	require.Equal(t, want, k.ids)
	require.Equal(t, int64(2), rep.TokensRevoked)
	require.Empty(t, rep.ControlError)
	require.True(t, f.tokenRevoked(t, first))
	require.True(t, f.tokenRevoked(t, second))
	require.Equal(t, StatusFrozen, mustGet(t, store, b.ID).Status)
}
