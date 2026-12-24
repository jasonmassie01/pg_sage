package grants

import (
	"context"
	"slices"
	"testing"

	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// openRevokeAttempt leaves the guard_revoke attempt a crashed or cancelled
// revoke of principal leaves behind: open, with no action, started age ago.
func openRevokeAttempt(t *testing.T, q Querier, principal, age string) int64 {
	t.Helper()
	var id int64
	err := q.QueryRow(context.Background(), `INSERT INTO sage.execution_attempt
		(database_name, effect_kind, content_hash, idempotency_key, operation, inverse,
		 pre_state, started_at)
		VALUES (current_database(), 'guard_revoke', 'stale', 'guard_revoke:' || $1,
		 'guard_revoke {}', '', jsonb_build_object('principal_id', $1::text),
		 clock_timestamp() - $2::interval)
		RETURNING id`, principal, age).Scan(&id)
	require.NoError(t, err)
	return id
}

type attemptRow struct {
	state, outcome, actionType string
}

func readAttempt(t *testing.T, q Querier, id int64) attemptRow {
	t.Helper()
	var r attemptRow
	err := q.QueryRow(context.Background(), `SELECT a.state, COALESCE(l.outcome, ''),
		COALESCE(l.action_type, '') FROM sage.execution_attempt a
		LEFT JOIN sage.action_log l ON l.id = a.action_id WHERE a.id = $1`, id).
		Scan(&r.state, &r.outcome, &r.actionType)
	require.NoError(t, err)
	return r
}

// A revoke that crashed or lost its connection before committing leaves an
// open guard_revoke:<principal> attempt. Its effect never committed (the
// attempt settles in the effect's transaction), so it must not block every
// later revoke of the principal: the next pass settles it failed and
// revokes.
func TestExpireDue_StaleOpenRevokeAttemptDoesNotBlockExpiry(t *testing.T) {
	f := newFixture(t)
	a, b := f.grantID(t), f.grantID(t)
	f.expireNow(t, a.ID, b.ID)
	stale := openRevokeAttempt(t, f.super, f.p.ID, "10 minutes")
	rep, err := f.manager.ExpireDue(context.Background(), f.target, Fence{}, 100)
	require.NoError(t, err)
	require.Empty(t, rep.Failed)
	slices.Sort(rep.Revoked)
	require.Equal(t, []int64{min(a.ID, b.ID), max(a.ID, b.ID)}, rep.Revoked)
	require.Equal(t, StateRevoked, f.row(t, a.ID).State)
	require.Equal(t, StateRevoked, f.row(t, b.ID).State)
	require.False(t, f.can(t, f.p.BrokerRole(), "id"), "expired privilege gone")
	got := readAttempt(t, f.super, stale)
	require.Equal(t, "failed", got.state)
	require.Equal(t, "failed", got.outcome)
	require.Equal(t, executor.ActionTypeGuardRevoke, got.actionType)
}

// A young open attempt may belong to a revoke still running elsewhere: the
// pass leaves it alone and the grant waits for a later pass.
func TestExpireDue_YoungOpenRevokeAttemptIsLeftToItsOwner(t *testing.T) {
	f := newFixture(t)
	g := f.grantID(t)
	f.expireNow(t, g.ID)
	live := openRevokeAttempt(t, f.super, f.p.ID, "0 seconds")
	rep, err := f.manager.ExpireDue(context.Background(), f.target, Fence{}, 100)
	require.NoError(t, err)
	require.Len(t, rep.Failed, 1)
	require.ErrorIs(t, rep.Failed[g.ID], executor.ErrIndeterminate)
	require.Equal(t, StateActive, f.row(t, g.ID).State)
	require.Equal(t, "indeterminate", readAttempt(t, f.super, live).state)
}

// Another principal's stale attempt is not this revoke's to settle.
func TestRevoke_SettlesOnlyItsPrincipalsStaleAttempt(t *testing.T) {
	f := newFixture(t)
	g := f.grantID(t)
	other := openRevokeAttempt(t, f.super, f.p.ID+"-other", "10 minutes")
	_, err := f.manager.Revoke(context.Background(), RevokeRequest{Target: f.target,
		GrantID: g.ID, Cause: CauseOperator, ApprovedBy: 1})
	require.NoError(t, err)
	require.Equal(t, "indeterminate", readAttempt(t, f.super, other).state)
}
