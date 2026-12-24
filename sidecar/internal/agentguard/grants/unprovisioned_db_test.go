package grants

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/agentguard"
	"github.com/pg-sage/sidecar/internal/agentguard/envbind"
	"github.com/pg-sage/sidecar/internal/auth"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// PG14 and PG15 cannot provision managed roles. A new principal on a later
// server has the same missing broker until a separate role approval succeeds.
type unexpectedGrantExecutor struct{ calls atomic.Int32 }

func (x *unexpectedGrantExecutor) Apply(context.Context, executor.ActionIntent) (int64, error) {
	x.calls.Add(1)
	return 0, errors.New("unprovisioned principal reached the executor")
}

func (*unexpectedGrantExecutor) StandingPolicyGate() policy.Gate { return nil }

func unprovisionedGrantFixture(t *testing.T) (*fixture, *unexpectedGrantExecutor) {
	t.Helper()
	ctx := t.Context()
	pool := testdb.PinnedPool(t, testdb.CreateDatabase(t, "grant_no_roles"))
	require.NoError(t, schema.Bootstrap(ctx, pool))
	f := &fixture{super: pool, schema: "public", store: agentguard.NewStore(pool)}
	require.NoError(t, pool.QueryRow(ctx, "SELECT current_database()").Scan(&f.db))
	admin, err := auth.CreateUser(ctx, pool, "grant@example.invalid", newUUID(t, pool), "admin")
	require.NoError(t, err)
	f.p, err = f.store.Create(ctx, agentguard.CreateRequest{
		Name: "no-roles", SponsorUserID: &admin, Profile: "readonly-analyst",
		EnvCeiling: agentguard.EnvProd, CreatedBy: "grant@example.invalid"})
	require.NoError(t, err)
	require.NotNil(t, f.p.SponsorUserID)
	f.manager, err = NewManager(f.store, Config{MaxDuration: 4 * time.Hour})
	require.NoError(t, err)
	x := &unexpectedGrantExecutor{}
	f.target = Target{Name: f.db, ID: newUUID(t, pool), Pool: pool, Env: envbind.EnvProd,
		Executor: x}
	return f, x
}

func TestUnprovisionedGrantRefusedBeforeEffects(t *testing.T) {
	f, x := unprovisionedGrantFixture(t)
	s := f.service(allow())
	ctx, user := t.Context(), *f.p.SponsorUserID
	in := f.capability("id")
	blocked, err := s.RequestCapability(ctx, "", in)
	require.NoError(t, err)
	require.Equal(t, VerdictBlocked, blocked.Verdict)
	require.Equal(t, string(agentguard.ReasonUnsponsored), blocked.ReasonCode)
	require.Zero(t, blocked.RequestID)
	in.DurationMinutes = 0
	invalid, err := s.RequestCapability(ctx, f.p.ID, in)
	require.ErrorIs(t, err, agentguard.ErrInvalid)
	require.Zero(t, invalid.RequestID)

	in.DurationMinutes = 1
	result, err := s.GrantNow(ctx, f.p.ID, in, 0)
	require.ErrorIs(t, err, agentguard.ErrApprovalRequired)
	require.Equal(t, GrantResult{}, result)
	for _, minutes := range []int{1, 240} {
		in.DurationMinutes = minutes
		result, err = s.GrantNow(ctx, f.p.ID, in, user)
		denied(t, err, ReasonNoRoles)
		require.Equal(t, GrantResult{}, result)
	}
	var n int
	err = f.super.QueryRow(ctx, "SELECT count(*) FROM sage.guard_grant_requests").Scan(&n)
	require.NoError(t, err)
	require.Zero(t, n)
	checkNoGrantEffects(t, f, x)
}

func TestUnprovisionedApprovalIsConsumedOnce(t *testing.T) {
	f, x := unprovisionedGrantFixture(t)
	ctx, user := t.Context(), *f.p.SponsorUserID
	s := f.service(allow())
	req, err := s.RequestCapability(ctx, f.p.ID, f.capability("id"))
	require.NoError(t, err)
	require.Equal(t, VerdictQueueApproval, req.Verdict)
	require.Positive(t, req.RequestID)
	before, err := GetRequest(ctx, f.super, req.RequestID)
	require.NoError(t, err)
	require.Equal(t, RequestPending, before.Status)
	require.Nil(t, before.DecidedBy)

	var wg sync.WaitGroup
	var results [2]GrantResult
	var errs [2]error
	for i := range errs {
		wg.Go(func() {
			results[i], errs[i] = s.Approve(ctx, f.db, f.p.ID, req.RequestID, user, before.Hash())
		})
	}
	wg.Wait()
	require.Equal(t, [2]GrantResult{}, results)
	if errors.Is(errs[0], ErrRequestNotPending) {
		errs[0], errs[1] = errs[1], errs[0]
	}
	denied(t, errs[0], ReasonNoRoles)
	require.ErrorIs(t, errs[1], ErrRequestNotPending)
	after, err := GetRequest(ctx, f.super, req.RequestID)
	require.NoError(t, err)
	require.Equal(t, RequestFailed, after.Status)
	require.Equal(t, string(ReasonNoRoles), after.ReasonCode)
	require.Equal(t, f.p.ID, after.PrincipalID)
	require.Equal(t, &user, after.DecidedBy)
	require.NotNil(t, after.DecidedAt)
	require.Empty(t, after.GrantIDs)
	checkRejectedGrantID(t, f, s, req.RequestID)
	checkNoGrantEffects(t, f, x)
}

// A consumed request number is never a lease on this empty registry.
func checkRejectedGrantID(t *testing.T, f *fixture, s *Service, id int64) {
	t.Helper()
	ctx := t.Context()
	c := f.checker()
	for _, malformed := range []string{"", "-1", "0", "9223372036854775808"} {
		ok, err := c.LeaseActive(ctx, f.p.ID, malformed, f.db)
		require.ErrorIs(t, err, agentguard.ErrInvalid)
		require.False(t, ok)
	}
	ok, err := c.LeaseActive(ctx, f.p.ID, strconv.FormatInt(id, 10), f.db)
	require.NoError(t, err)
	require.False(t, ok)
	revoke, err := s.RevokeNow(ctx, f.db, f.p.ID, id, *f.p.SponsorUserID)
	require.ErrorIs(t, err, agentguard.ErrNotFound)
	require.Equal(t, RevokeResult{}, revoke)
}

func checkNoGrantEffects(t *testing.T, f *fixture, x *unexpectedGrantExecutor) {
	t.Helper()
	require.Zero(t, x.calls.Load())
	var clean bool
	err := f.super.QueryRow(t.Context(), `SELECT
 NOT EXISTS (SELECT FROM sage.guard_grants)
 AND NOT EXISTS (SELECT FROM sage.guard_cluster_roles)
 AND NOT EXISTS (SELECT FROM sage.action_log WHERE principal_id=$1)
 AND NOT EXISTS (SELECT FROM sage.action_queue WHERE principal_id=$1)
 AND NOT EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname IN ($2,$3))`,
		f.p.ID, f.p.BrokerRole(), f.p.LoginRole()).Scan(&clean)
	require.NoError(t, err)
	require.True(t, clean, "refused request left a role, grant, action or queue row")
}
