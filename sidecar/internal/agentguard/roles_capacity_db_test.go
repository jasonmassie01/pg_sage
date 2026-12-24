package agentguard

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// Coordinate entry to the real executor callback after both authorizations.
// No role SQL, catalog read, attempt receipt or action log is simulated.
type togetherApplier struct {
	Applier
	ready chan struct{}
}

func (a togetherApplier) Apply(ctx context.Context, in executor.ActionIntent) (int64, error) {
	run := in.Execute
	in.Execute = func(ctx context.Context, d executor.ActionPolicyDecision) (int64, error) {
		select {
		case a.ready <- struct{}{}:
		case <-a.ready:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
		return run(ctx, d)
	}
	return a.Applier.Apply(ctx, in)
}

func limitedRolePool(t *testing.T, source *pgxpool.Pool, size int32) *pgxpool.Pool {
	t.Helper()
	cfg := source.Config()
	cfg.MaxConns = size
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

func limitedRequest(f *roleFixture, p Principal, pool *pgxpool.Pool) RoleRequest {
	req := f.request(p)
	req.Cluster.Admin = pool
	req.Cluster.Databases = []ClusterDatabase{{Name: f.db, Pool: pool}}
	return req
}

func TestGuardRoleReceiptCapacity(t *testing.T) {
	f := newRoleFixture(t)
	a, b := f.principal(t), f.principal(t)
	pool := limitedRolePool(t, f.admin, 2)
	req := limitedRequest(f, a, pool)
	other := limitedRequest(f, b, pool)
	runTogether(t, f, req, req, false)
	runTogether(t, f, req, other, false)
	for _, p := range []Principal{a, b} {
		who, _, err := f.brokerLogin(t, p)
		require.NoError(t, err)
		require.Equal(t, p.BrokerRole(), who)
	}
	runTogether(t, f, req, other, true)
	for _, p := range []Principal{a, b} {
		require.False(t, f.roleExists(t, p.BrokerRole()))
		require.False(t, f.roleExists(t, p.LoginRole()))
	}
}

func runTogether(t *testing.T, f *roleFixture, a, b RoleRequest, retire bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var done sync.WaitGroup
	ready := make(chan struct{})
	var ids [2]int64
	var errs [2]error
	for i, req := range []RoleRequest{a, b} {
		manager, err := NewRoleManager(f.store, f.manager.keyring, DefaultRoleConfig())
		require.NoError(t, err)
		req.Executor = togetherApplier{req.Executor, ready}
		done.Go(func() {
			var res RoleResult
			if retire {
				res, errs[i] = manager.Retire(ctx, req)
			} else {
				res, errs[i] = manager.Ensure(ctx, req)
			}
			ids[i] = res.ActionID
		})
	}
	done.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	require.NotEqual(t, ids[0], ids[1])
	for i, req := range []RoleRequest{a, b} {
		var n int
		err := f.super.QueryRow(ctx, `SELECT count(*) FROM sage.execution_attempt x
 JOIN sage.action_log l ON x.action_id=l.id AND l.action_type=x.effect_kind
 WHERE x.state='recorded' AND l.id=$1 AND l.principal_id=$2 AND l.outcome='success'`,
			ids[i], req.PrincipalID).Scan(&n)
		require.NoError(t, err)
		require.Equal(t, 1, n)
	}
}

func TestGuardRoleSingleConnectionCannotPublishAttempt(t *testing.T) {
	f := newRoleFixture(t)
	p := f.principal(t)
	req := limitedRequest(f, p, limitedRolePool(t, f.admin, 1))
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	for _, run := range []func(context.Context, RoleRequest) (RoleResult, error){
		f.manager.Ensure, f.manager.Retire,
	} {
		got, err := run(ctx, req)
		require.ErrorIs(t, err, ErrUnavailable)
		require.Zero(t, got.ActionID)
		require.NoError(t, ctx.Err())
	}
	require.False(t, f.roleExists(t, p.BrokerRole()))
	require.False(t, f.roleExists(t, p.LoginRole()))
}

// Pool admission also applies to posture-only servers. No managed roles are needed.
func TestGuardChangeCapacityBounds(t *testing.T) {
	base := testdb.Pool(t)
	one := limitedRolePool(t, base, 1)
	two := limitedRolePool(t, base, 2)
	three := limitedRolePool(t, base, 3)
	for _, test := range []struct {
		pool *pgxpool.Pool
		hold bool
	}{{nil, false}, {one, false}, {two, true}} {
		_, release, err := ReserveChange(t.Context(), test.pool, test.hold)
		require.ErrorIs(t, err, ErrUnavailable)
		require.True(t, release == nil)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	_, release, err := ReserveChange(ctx, three, true)
	require.NoError(t, err)
	defer release()
	_, blocked, err := reserveChange(ctx, three, true, true)
	require.ErrorIs(t, err, ErrUnavailable)
	require.True(t, blocked == nil)
	require.NoError(t, ctx.Err())
	release()
	_, retry, err := reserveChange(ctx, three, true, true)
	require.NoError(t, err)
	retry()
}

func TestGuardChangeSlotsReleased(t *testing.T) {
	base := testdb.Pool(t)
	a := limitedRolePool(t, base, 2)
	b := limitedRolePool(t, base, 3)
	_, release, err := ReserveChange(t.Context(), a, false)
	require.NoError(t, err)
	defer release()
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	_, waiting, err := ReserveChange(ctx, a, false)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.True(t, waiting == nil)
	require.Equal(t, int32(0), a.Stat().AcquiredConns())

	// A second pool with three sessions can still admit two transactions.
	other, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	_, first, err := ReserveChange(other, b, false)
	require.NoError(t, err)
	_, second, err := ReserveChange(other, b, false)
	require.NoError(t, err)
	first()
	second()
	release()
	stop()
	_, waiting, err = ReserveChange(other, a, false)
	require.ErrorIs(t, err, context.Canceled)
	require.True(t, waiting == nil)
	_, again, err := ReserveChange(t.Context(), a, false)
	require.NoError(t, err)
	again()
	changeSlots.Lock()
	defer changeSlots.Unlock()
	require.True(t, changeSlots.byPool[a] == nil && changeSlots.byPool[b] == nil)
}

func TestGuardRoleRetireCleanup(t *testing.T) {
	f := newRoleFixture(t)
	p := f.principal(t)
	pool := limitedRolePool(t, f.admin, 2)
	req := limitedRequest(f, p, pool)
	_, err := f.manager.Ensure(t.Context(), req)
	require.NoError(t, err)

	// Let temporary INHERIT commit, then refuse DROP OWNED in the database.
	cfg := f.admin.Config()
	cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	readOnly, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(readOnly.Close)
	req.Cluster.Databases[0].Pool = readOnly
	got, err := f.manager.Retire(t.Context(), req)
	require.ErrorIs(t, err, executor.ErrExecutedButUnrecorded)
	require.ErrorContains(t, err, "read-only transaction")
	require.Zero(t, got.ActionID)
	require.True(t, f.roleExists(t, p.BrokerRole()))
	require.True(t, f.roleExists(t, p.LoginRole()))
	self, err := SelfCheck(t.Context(), pool)
	require.NoError(t, err)
	require.Empty(t, self.Inherits)
	var n int
	err = f.super.QueryRow(t.Context(), `SELECT count(*) FROM sage.execution_attempt
 WHERE effect_kind='guard_role_retire' AND state='executed_but_unrecorded'
 AND pre_state->>'principal_id'=$1`, p.ID).Scan(&n)
	require.NoError(t, err)
	require.Equal(t, 1, n)

	// Cleanup must report a lost admin pool, even after caller cancellation.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	pool.Close()
	run := retireRun{m: f.manager, req: req}
	err = run.restoreMembership(ctx, []string{p.BrokerRole(), p.LoginRole()})
	require.ErrorContains(t, err, "restore")
	require.ErrorContains(t, err, p.ID)
	require.ErrorContains(t, err, "closed pool")
}

func TestGuardChangePreheldReview(t *testing.T) {
	f := newKillFixture(t)
	p, _ := f.ensured(t)
	first := freezeForReview(t, f, p, f.newAdmin(t))
	b := f.newAdmin(t)
	cfg := f.super.Config()
	cfg.MaxConns = 3
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	f.sw.store = NewStore(pool)
	f.targets[0].Pool = pool

	// An admitted grant or revoke needs the third session for its receipt.
	_, release, err := ReserveChange(t.Context(), pool, true)
	require.NoError(t, err)
	defer release()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	got, err := f.sw.reviewedUnfreeze(ctx, unfreezeBy(p, b, "review"))
	require.ErrorIs(t, err, ErrUnavailable)
	require.NoError(t, ctx.Err())
	require.False(t, got.Applied || got.Pending || got.Unresolved)
	requireManualRolesDisabled(t, f, p)
	release()
	done, err := f.sw.reviewedUnfreeze(t.Context(), unfreezeBy(p, b, "review"))
	require.NoError(t, err)
	require.True(t, done.Applied && !done.Pending)
	require.Equal(t, first.RequestID, done.RequestID)
}
