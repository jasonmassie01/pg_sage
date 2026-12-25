package agentguard

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// Model a restored control database whose registration predates the DBA's
// current role pair. The fixture's sealed value is intentionally unrelated
// to any live login. This sets up control data only, never provisioning.
func seedStaleRegistration(t *testing.T, f *killFixture, p Principal) {
	t.Helper()
	ctx, kr := t.Context(), f.manager.keyring
	cr := ClusterRole{PrincipalID: p.ID, ClusterKey: f.cluster.Key,
		LoginRole: p.LoginRole(), BrokerRole: p.BrokerRole()}
	old, err := newBrokerSecret()
	require.NoError(t, err)
	require.NoError(t, f.store.saveClusterRole(ctx, kr, cr, old))
	records, err := f.store.ClusterRolesOn(ctx, cr.ClusterKey)
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.Equal(t, p.ID, records[0].PrincipalID)
	require.Equal(t, RoleStatusActive, records[0].Status)
	for _, name := range []string{p.LoginRole(), p.BrokerRole()} {
		row, err := f.store.RoleByName(ctx, cr.ClusterKey, name)
		require.NoError(t, err)
		require.Equal(t, records[0], row)
	}
	role, value, err := f.store.BrokerCredential(ctx, kr, p.ID, cr.ClusterKey)
	require.NoError(t, err)
	require.True(t, role == cr.BrokerRole && value == old)
}

func requireSnapshotDenied(t *testing.T, f *killFixture, p Principal, status string) {
	t.Helper()
	role, value, err := f.store.BrokerCredential(t.Context(), f.manager.keyring, p.ID,
		f.cluster.Key)
	denial, ok := IsDenied(err)
	require.True(t, ok)
	require.Equal(t, ReasonFrozen, denial.Reason)
	require.Contains(t, denial.Detail, status)
	require.True(t, role == "" && value == "")
}

func TestManualRoleRecoverySnapshotSession(t *testing.T) {
	f, p := manualGuard(t)
	ctx, key := t.Context(), f.cluster.Key
	manualBrokerSession(t, f, p)
	seedStaleRegistration(t, f, p)
	rows, err := CheckBackends(ctx, f.admin, f.store, key)
	require.NoError(t, err)
	_, found := findingFor(rows, p.BrokerRole())
	require.False(t, found)
	err = f.store.SetClusterRoleStatus(ctx, p.ID, key, "invalid", nil)
	require.ErrorIs(t, err, ErrInvalid)
	err = f.store.SetClusterRoleStatus(ctx, p.ID, uniqName("elsewhere"), RoleStatusKilled, nil)
	require.ErrorIs(t, err, ErrNotFound)
	require.NoError(t, f.store.SetClusterRoleStatus(ctx, p.ID, key, RoleStatusKilled, nil))
	requireSnapshotDenied(t, f, p, RoleStatusKilled)
	rows, err = CheckBackends(ctx, f.admin, f.store, key)
	require.NoError(t, err)
	finding, found := findingFor(rows, p.BrokerRole())
	require.True(t, found)
	require.Equal(t, 1, finding.Sessions)
	require.Contains(t, finding.Problems, "is registered as killed but connected")
	rep, err := f.sw.Kill(ctx, killPrincipal(p))
	require.NoError(t, err)
	require.True(t, rep.Verified)
	require.Len(t, rep.Databases, 1)
	require.Equal(t, 1, rep.Databases[0].BackendsTerminated)
	require.Zero(t, countBackends(t, f.super, p.BrokerRole()))
	requireManualRolesDisabled(t, f, p)
	requireSnapshotDenied(t, f, p, RoleStatusKilled)
}

func TestManualRoleRecoverySnapshotRefusals(t *testing.T) {
	f, p := manualGuard(t)
	ctx, key := t.Context(), f.cluster.Key
	seedStaleRegistration(t, f, p)
	token := f.agentToken(t, p).ID
	for _, revoked := range []int64{1, 0} {
		rep, err := f.sw.Kill(ctx, killPrincipal(p))
		require.NoError(t, err)
		require.True(t, rep.Verified)
		require.Empty(t, rep.ControlError)
		require.Equal(t, revoked, rep.TokensRevoked)
		row, err := f.store.ClusterRolesOf(ctx, p.ID, key)
		require.NoError(t, err)
		require.NotNil(t, row)
		require.Equal(t, RoleStatusKilled, row.Status)
		prior, err := ParsePriorAttrs(row.PriorAttrs)
		require.NoError(t, err)
		require.Equal(t, PriorAttrs{
			p.BrokerRole(): {Login: true, ConnectionLimit: 4},
			p.LoginRole():  {Login: false, ConnectionLimit: 4},
		}, prior)
		requireSnapshotDenied(t, f, p, RoleStatusKilled)
	}
	a, b := f.newAdmin(t), f.newAdmin(t)
	first, err := f.sw.reviewedUnfreeze(ctx, unfreezeBy(p, a, "review"))
	require.NoError(t, err)
	require.True(t, first.Pending && !first.Applied)
	second := unfreezeBy(p, b, "confirm")
	f.targets[0].Executor = nil
	denied, err := f.sw.reviewedUnfreeze(ctx, second)
	require.ErrorIs(t, err, ErrUnavailable)
	require.ErrorContains(t, err, key)
	require.Equal(t, UnfreezeResult{}, denied)
	f.targets[0].Executor = f.exec
	denied, err = f.sw.reviewedUnfreeze(ctx, second)
	require.Equal(t, "observe_only", withheldReason(t, err))
	require.Equal(t, UnfreezeResult{}, denied)
	checkBlockedSnapshotRecovery(t, f, p, first, second)
	checkRetiredSnapshot(t, f, p, first, second)
	require.True(t, f.tokenRevoked(t, token))
}

// Hold the second role's catalog row. Even an approved recovery may not
// leave a partially restored broker. Older servers can refuse before DDL.
func checkBlockedSnapshotRecovery(t *testing.T, f *killFixture, p Principal,
	first UnfreezeResult, second UnfreezeRequest) {
	t.Helper()
	ctx := t.Context()
	f.exec.WithPolicyGate(policy.NewGate(policy.GateConfig{
		Runtime: func(context.Context, policy.ActionRequest) (policy.RuntimeState, error) {
			return policy.RuntimeState{ExecutorEnabled: true, ExecutionMode: "auto",
				TrustLevel: policy.TrustAdvisory}, nil
		},
		Policy: func(context.Context, policy.ActionRequest) (policy.Document, error) {
			return policy.UnattendedProfile(), nil
		},
	}))
	f.cfg.Roles.RoleChangeLockTimeout = 200 * time.Millisecond
	f.rebuild(t)
	tx, err := f.super.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() {
		if err := tx.Rollback(context.Background()); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Errorf("release recovery lock: %v", err)
		}
	})
	_, err = tx.Exec(ctx, "ALTER ROLE "+ident(p.LoginRole())+" CONNECTION LIMIT 3")
	require.NoError(t, err)
	result, err := f.sw.reviewedUnfreeze(ctx, second)
	require.Error(t, err)
	if serverVersionNum(t, f.super) >= MinRoleServerVersion {
		require.True(t, isLockTimeout(err), "expected catalog lock timeout, got %v", err)
	}
	require.Equal(t, UnfreezeResult{}, result)
	require.NoError(t, tx.Rollback(ctx))
	requireManualRolesDisabled(t, f, p)
	requireSnapshotDenied(t, f, p, RoleStatusKilled)
	require.Equal(t, StatusFrozen, mustGet(t, f.store, p.ID).Status)
	var pending bool
	err = f.super.QueryRow(ctx, `SELECT status = 'pending' AND decided_at IS NULL
		AND approved_by_user IS NULL FROM sage.guard_unfreeze_requests WHERE id = $1`,
		first.RequestID).Scan(&pending)
	require.NoError(t, err)
	require.True(t, pending)
}

func checkRetiredSnapshot(t *testing.T, f *killFixture, p Principal,
	first UnfreezeResult, second UnfreezeRequest) {
	t.Helper()
	ctx, key := t.Context(), f.cluster.Key
	bad := []byte(`{"not_an_agent":{"login":true}}`)
	require.NoError(t, f.store.SetClusterRoleStatus(ctx, p.ID, key, RoleStatusKilled, bad))
	rejected, err := f.sw.reviewedUnfreeze(ctx, second)
	require.ErrorIs(t, err, ErrInvalid)
	require.Equal(t, UnfreezeResult{}, rejected)
	require.Equal(t, StatusFrozen, mustGet(t, f.store, p.ID).Status)
	requireManualRolesDisabled(t, f, p)
	// The operator retires the obsolete record. The old snapshot must
	// never be used to restore a role or return a sealed credential.
	require.NoError(t, f.store.SetClusterRoleStatus(ctx, p.ID, key, RoleStatusRetired, nil))
	// Retirement changes the reviewed role set. The first decision cannot
	// be transferred to a replacement plan, even one with no managed roles.
	next, err := f.sw.reviewedUnfreeze(ctx, second)
	require.NoError(t, err)
	actor := admin{id: second.ActorUserID, email: second.Actor}
	checkPendingReplaced(t, f, first, next, actor, "superseded")
	requireManualRolesDisabled(t, f, p)
	require.Equal(t, StatusFrozen, mustGet(t, f.store, p.ID).Status)
	done, err := f.sw.reviewedUnfreeze(ctx, unfreezeBy(p, f.newAdmin(t), "review retired role"))
	require.NoError(t, err)
	require.True(t, done.Applied && !done.Pending)
	require.Equal(t, next.RequestID, done.RequestID)
	require.Empty(t, done.Clusters)
	require.Equal(t, StatusActive, mustGet(t, f.store, p.ID).Status)
	requireSnapshotDenied(t, f, p, RoleStatusRetired)
	requireManualRolesDisabled(t, f, p)
	var successes int
	err = f.super.QueryRow(ctx, `SELECT count(*) FROM sage.action_log WHERE principal_id = $1
		AND action_type = 'guard_unfreeze' AND outcome = 'success'`, p.ID).Scan(&successes)
	require.NoError(t, err)
	require.Zero(t, successes)
}
