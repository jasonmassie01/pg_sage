package agentguard

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// An operator may already have created agent roles on a posture-only server.
// The real executor runs in observation mode. It must allow containment while
// refusing ordinary changes even on a server capable of managing roles.
func manualGuard(t *testing.T) (*killFixture, Principal) {
	t.Helper()
	pool := livePool(t)
	testdb.LockAgentRoles(t)
	s := NewStore(pool)
	manager, err := NewRoleManager(s, testKeyring(t), DefaultRoleConfig())
	require.NoError(t, err)
	r := &roleFixture{super: pool, dsn: testdb.SkipUnlessLive(t), store: s,
		db: currentDatabase(t, pool), manager: manager}
	r.admin = r.createAdmin(t)
	r.cluster = Cluster{Key: uniqName("manual"), Admin: r.admin}
	r.exec = executor.New(r.admin, config.DefaultConfig(), time.Now().Add(-40*24*time.Hour),
		func(string, string, ...any) {})
	r.exec.WithPolicyGate(policy.NewGate(policy.GateConfig{
		Runtime: func(context.Context, policy.ActionRequest) (policy.RuntimeState, error) {
			return policy.RuntimeState{ExecutorEnabled: true, ExecutionMode: "auto",
				TrustLevel: policy.TrustObservation}, nil
		},
		Policy: func(context.Context, policy.ActionRequest) (policy.Document, error) {
			return policy.UnattendedProfile(), nil
		},
	}))
	f := &killFixture{roleFixture: r, cfg: DefaultKillConfig(), memory: &fakeMemory{},
		fallback: NewFallbackLog(filepath.Join(t.TempDir(), "manual.log")),
		targets: []KillTarget{{Name: r.db, Pool: r.admin, Executor: r.exec,
			ClusterKey: r.cluster.Key}}}
	f.grantSignal(t, true)
	f.grantRole(t, "pg_monitor")
	f.rebuild(t)
	sponsor := createUser(t, pool, "admin")
	p := newPrincipal(t, s, &sponsor)
	createManualPair(t, f, p)
	return f, p
}

// No password or CONNECT grant. Only a successful CREATE registers cleanup.
// Membership gives the pre-effect receipt a real edge to capture on every major.
func createManualPair(t *testing.T, f *killFixture, p Principal) {
	t.Helper()
	ctx := t.Context()
	for _, name := range []string{p.LoginRole(), p.BrokerRole()} {
		_, err := f.admin.Exec(ctx, roleStatement(false, name, name == p.BrokerRole(), 4))
		require.NoError(t, err)
		trackRole(name)
		t.Cleanup(func() {
			if _, err := f.super.Exec(context.Background(), "DROP ROLE "+ident(name)); err != nil {
				t.Errorf("drop owned fixture role %s: %v", name, err)
				return
			}
			untrackRole(name)
		})
	}
	_, err := f.super.Exec(ctx, "GRANT "+ident(p.LoginRole())+" TO "+ident(p.BrokerRole()))
	require.NoError(t, err)
}

func TestManualRoleRequestsPreserveCatalog(t *testing.T) {
	f, p := manualGuard(t)
	ctx := t.Context()
	version := serverVersionNum(t, f.super)
	before, err := ReadRoleState(ctx, f.super, p.BrokerRole())
	require.NoError(t, err)
	require.True(t, before.CanLogin)
	require.Equal(t, []string{p.LoginRole()}, before.MemberOf)
	req := f.request(p)
	req.Approval = Approval{}
	out, err := f.manager.Ensure(ctx, req)
	require.ErrorIs(t, err, ErrApprovalRequired)
	require.Equal(t, RoleResult{}, out)
	req = f.request(p)
	req.RotateCredential = true
	type outcome struct {
		result RoleResult
		err    error
	}
	results := make(chan outcome, 2)
	for _, op := range []func(context.Context, RoleRequest) (RoleResult, error){
		f.manager.Ensure, f.manager.Retire,
	} {
		go func() {
			r, e := op(ctx, req)
			results <- outcome{r, e}
		}()
	}
	for _, got := range []outcome{<-results, <-results} {
		if version < MinRoleServerVersion {
			require.ErrorIs(t, got.err, ErrRoleManagementUnsupported)
			require.Equal(t, RoleResult{}, got.result)
		} else {
			require.Equal(t, "observe_only", withheldReason(t, got.err))
			require.False(t, got.result.Created || got.result.Rotated)
		}
	}
	after, err := ReadRoleState(ctx, f.super, p.BrokerRole())
	require.NoError(t, err)
	require.Equal(t, before, after)
	requireUnmanaged(t, f, p)
}

func requireUnmanaged(t *testing.T, f *killFixture, p Principal) {
	t.Helper()
	ctx := t.Context()
	roles, err := f.store.ClusterRoles(ctx, p.ID)
	require.NoError(t, err)
	require.Empty(t, roles)
	role, password, err := f.store.BrokerCredential(ctx, f.manager.keyring, p.ID, f.cluster.Key)
	require.ErrorIs(t, err, ErrNotFound)
	require.True(t, role == "" && password == "")
	var n int
	err = f.super.QueryRow(ctx, `SELECT count(*) FROM sage.execution_attempt
		WHERE pre_state->>'principal_id' = $1
		AND effect_kind IN ('guard_role_ensure', 'guard_role_retire', 'guard_unfreeze')`,
		p.ID).Scan(&n)
	require.NoError(t, err)
	require.Zero(t, n)
}

func TestManualRoleKillCapturesMembership(t *testing.T) {
	f, p := manualGuard(t)
	ctx := t.Context()
	a, b := f.newAdmin(t), f.newAdmin(t)
	other := newPrincipal(t, f.store, &a.id)
	ours := f.pendingApproval(t, p, "approved")
	theirs := f.pendingApproval(t, other, "pending")
	id := f.agentToken(t, p).ID
	report, err := f.sw.Kill(ctx, killPrincipal(p))
	require.NoError(t, err)
	require.True(t, report.Verified)
	require.Empty(t, report.ControlError)
	require.Equal(t, []string{p.ID}, report.Principals)
	require.Equal(t, "cancelled_kill", f.queueStatus(t, ours))
	require.Equal(t, "pending", f.queueStatus(t, theirs))
	require.Equal(t, StatusActive, mustGet(t, f.store, other.ID).Status)
	require.True(t, f.tokenRevoked(t, id))
	require.Len(t, report.Databases, 1)
	db := report.Databases[0]
	require.Equal(t, 2, db.RolesDisabled)
	entries, err := f.fallback.Entries()
	require.NoError(t, err)
	require.Empty(t, entries, "a healthy executor must capture the pre-effect role state")
	require.False(t, db.Direct)
	require.Positive(t, db.ActionID)
	requireManualReceipt(t, f, p, db.ActionID)
	first, err := f.sw.reviewedUnfreeze(ctx, unfreezeBy(p, a, "incident closed"))
	require.NoError(t, err)
	require.True(t, first.Pending && !first.Applied)
	require.Equal(t, StatusFrozen, mustGet(t, f.store, p.ID).Status)
	second, err := f.sw.reviewedUnfreeze(ctx, unfreezeBy(p, b, "verified"))
	require.NoError(t, err)
	require.True(t, second.Applied && !second.Pending)
	require.Empty(t, second.Clusters)
	require.Equal(t, StatusActive, mustGet(t, f.store, p.ID).Status)
	require.True(t, f.tokenRevoked(t, id))
	for _, name := range []string{p.LoginRole(), p.BrokerRole()} {
		login, limit := f.attrs(t, name)
		require.False(t, login, "unfreeze cannot restore an unmanaged role")
		require.Zero(t, limit)
	}
	requireUnmanaged(t, f, p)
}

func requireManualReceipt(t *testing.T, f *killFixture, p Principal, action int64) {
	t.Helper()
	var n int
	err := f.super.QueryRow(t.Context(), `SELECT count(*)
		FROM sage.execution_attempt a
		JOIN sage.action_log l ON l.id = a.action_id
		CROSS JOIN LATERAL jsonb_array_elements(a.pre_state->'roles') AS r
		CROSS JOIN LATERAL jsonb_array_elements(r->'membership') AS m
		WHERE l.id = $1 AND l.principal_id = $2 AND l.outcome = 'success'
		AND a.state = 'recorded' AND a.effect_kind = 'guard_kill'
		AND jsonb_array_length(a.pre_state->'roles') = 2
		AND r->>'name' = $3 AND r->>'login' = 'true' AND r->>'connection_limit' = '4'
		AND (m->>'member')::oid = (r->>'oid')::oid
		AND (m->>'roleid')::oid = (SELECT oid FROM pg_roles WHERE rolname = $4)`,
		action, p.ID, p.BrokerRole(), p.LoginRole()).Scan(&n)
	require.NoError(t, err)
	require.Equal(t, 1, n, "the original broker membership must survive in the receipt")
}

func TestManualRoleFreezeFallbackReconcilesOnce(t *testing.T) {
	f, p := manualGuard(t)
	ctx := t.Context()
	f.targets[0].Executor = nil
	f.rebuild(t)
	req := FreezeRequest{PrincipalID: p.ID, Actor: "on-call"}
	invalid, err := f.sw.Freeze(ctx, req)
	require.ErrorIs(t, err, ErrInvalid)
	require.Empty(t, invalid.Databases)
	require.Equal(t, StatusActive, mustGet(t, f.store, p.ID).Status)
	req.Reason = "investigate manually created role"
	rep, err := f.sw.Freeze(ctx, req)
	require.NoError(t, err)
	require.True(t, rep.Verified)
	require.Len(t, rep.Databases, 1)
	require.True(t, rep.Databases[0].Direct)
	require.Zero(t, rep.Databases[0].ActionID)
	require.Equal(t, StatusFrozen, mustGet(t, f.store, p.ID).Status)
	login, limit := f.attrs(t, p.BrokerRole())
	require.False(t, login)
	require.Zero(t, limit)
	entries, err := f.fallback.Entries()
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, p.ID, entries[0].PrincipalID)
	require.Equal(t, "guard_freeze", entries[0].ActionType)
	require.Len(t, entries[0].Statements, 2)
	for _, want := range []int{1, 0} {
		n, err := f.sw.ReconcileFallback(ctx)
		require.NoError(t, err)
		require.Equal(t, want, n)
	}
	var n int
	err = f.super.QueryRow(ctx, `SELECT count(*) FROM sage.action_log
		WHERE principal_id = $1 AND action_type = 'guard_freeze'
		AND outcome = 'success' AND after_state->>'reason' = $2`, p.ID, req.Reason).Scan(&n)
	require.NoError(t, err)
	require.Equal(t, 1, n)
}
