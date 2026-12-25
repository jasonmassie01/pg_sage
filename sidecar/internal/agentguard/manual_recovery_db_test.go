package agentguard

import (
	"context"
	"errors"
	"testing"

	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// On an older server the control plane can lift its own freeze. That never
// authorizes restoring login for roles managed separately by the DBA.
func TestManualRoleRecoveryPreconditions(t *testing.T) {
	f, p := manualGuard(t)
	ctx, a := t.Context(), f.newAdmin(t)
	req := unfreezeBy(p, a, "reviewed")
	reject := func(r UnfreezeRequest, want error) {
		t.Helper()
		got, err := f.sw.reviewedUnfreeze(ctx, r)
		require.ErrorIs(t, err, want)
		require.Equal(t, UnfreezeResult{}, got)
	}
	reject(req, ErrNotFrozen)
	ghost := req
	ghost.PrincipalID = "agp_qqqqqqqqqqqqqqqqqqqq"
	reject(ghost, ErrNotFound)
	token := f.agentToken(t, p).ID
	rep, err := f.sw.Freeze(ctx, FreezeRequest{PrincipalID: p.ID, Reason: "check", Actor: a.email})
	require.NoError(t, err)
	require.True(t, rep.Verified)
	reject(UnfreezeRequest{PrincipalID: p.ID, Actor: a.email}, ErrApprovalRequired)
	f.sw.store = NewStore(nil)
	reject(req, ErrUnavailable)
	release, err := f.sw.reviewedRelease(ctx, ReleaseRequest{Scope: KillScopeDatabase, Database: f.db,
		Actor: a.email, ActorUserID: a.id})
	require.ErrorIs(t, err, ErrUnavailable)
	require.Equal(t, UnfreezeResult{}, release)
	f.sw.store = f.store
	f.sw.keyring = nil
	reject(req, ErrEncryptionKeyRequired)
	f.sw.keyring = f.manager.keyring
	detached := errors.New("target list unavailable")
	f.sw.targets = func(context.Context) ([]KillTarget, error) { return nil, detached }
	reject(req, detached)
	require.Equal(t, StatusFrozen, mustGet(t, f.store, p.ID).Status)
	f.rebuild(t)
	done, err := f.sw.reviewedUnfreeze(ctx, req)
	require.NoError(t, err)
	require.Equal(t, UnfreezeResult{Applied: true, Quorum: 1}, done)
	require.Equal(t, StatusActive, mustGet(t, f.store, p.ID).Status)
	require.False(t, f.tokenRevoked(t, token))
	requireManualRolesDisabled(t, f, p)
	requireUnmanaged(t, f, p)
}

func requireManualRolesDisabled(t *testing.T, f *killFixture, p Principal) {
	t.Helper()
	for _, role := range []string{p.LoginRole(), p.BrokerRole()} {
		login, limit := f.attrs(t, role)
		require.False(t, login, role)
		require.Zero(t, limit, role)
	}
}

func TestManualRoleRecoverySingleOperatorAudit(t *testing.T) {
	f, p := manualGuard(t)
	ctx, a := t.Context(), f.newAdmin(t)
	f.cfg.SingleOperatorMode = true
	f.rebuild(t)
	token := f.agentToken(t, p).ID
	rep, err := f.sw.Kill(ctx, killPrincipal(p))
	require.NoError(t, err)
	require.True(t, rep.Verified)
	denied, err := f.sw.reviewedUnfreeze(ctx, unfreezeBy(p, a, ""))
	require.ErrorIs(t, err, ErrInvalid)
	require.False(t, denied.Pending || denied.Applied)
	require.Equal(t, StatusFrozen, mustGet(t, f.store, p.ID).Status)
	req := unfreezeBy(p, a, "on call alone after incident review")
	done, err := f.sw.reviewedUnfreeze(ctx, req)
	require.NoError(t, err)
	require.Equal(t, UnfreezeResult{Applied: true, Quorum: 1, SingleOperator: true}, done)
	var by string
	err = f.super.QueryRow(ctx, `SELECT cleared_by FROM sage.guard_freezes
		WHERE scope = 'principal' AND target = $1 AND kill_id = $2 AND cleared_at IS NOT NULL`,
		p.ID, rep.KillID).Scan(&by)
	require.NoError(t, err)
	require.Equal(t, a.email+" (single operator: "+req.Reason+")", by)
	require.Equal(t, StatusActive, mustGet(t, f.store, p.ID).Status)
	require.True(t, f.tokenRevoked(t, token))
	requireManualRolesDisabled(t, f, p)
	requireUnmanaged(t, f, p)
}

func TestManualRoleRecoveryExpiredQuorum(t *testing.T) {
	f, p := manualGuard(t)
	ctx, a, b := t.Context(), f.newAdmin(t), f.newAdmin(t)
	rep, err := f.sw.Kill(ctx, killPrincipal(p))
	require.NoError(t, err)
	require.True(t, rep.Verified)
	first, err := f.sw.reviewedUnfreeze(ctx, unfreezeBy(p, a, "review"))
	require.NoError(t, err)
	require.True(t, first.Pending && !first.Applied)
	require.Positive(t, first.RequestID)
	again, err := f.sw.reviewedUnfreeze(ctx, unfreezeBy(p, a, "repeated review"))
	require.NoError(t, err)
	require.Equal(t, first, again)
	sponsor := admin{id: *p.SponsorUserID, email: "sponsor@example.invalid"}
	blocked, err := f.sw.reviewedUnfreeze(ctx, unfreezeBy(p, sponsor, "approve"))
	require.ErrorIs(t, err, ErrSponsorCannotApprove)
	require.False(t, blocked.Pending || blocked.Applied)
	// Move the approval window into the past without depending on scheduler timing.
	tag, err := f.super.Exec(ctx, `UPDATE sage.guard_unfreeze_requests
		SET requested_at = now() - interval '1 hour', expires_at = now() - interval '1 second'
		WHERE id = $1 AND status = 'pending' AND decided_at IS NULL`, first.RequestID)
	require.NoError(t, err)
	require.Equal(t, int64(1), tag.RowsAffected())
	next, err := f.sw.reviewedUnfreeze(ctx, unfreezeBy(p, b, "new window"))
	require.NoError(t, err)
	require.True(t, next.Pending && !next.Applied)
	require.Equal(t, b.email, next.RequestedBy)
	require.NotEqual(t, first.RequestID, next.RequestID)
	var expired bool
	err = f.super.QueryRow(ctx, `SELECT status = 'expired' AND decided_at IS NOT NULL
		AND approved_by_user IS NULL FROM sage.guard_unfreeze_requests WHERE id = $1`,
		first.RequestID).Scan(&expired)
	require.NoError(t, err)
	require.True(t, expired)
	require.Equal(t, StatusFrozen, mustGet(t, f.store, p.ID).Status)
	raceManualApprovals(t, f, p, next, a, f.newAdmin(t))
	requireManualRolesDisabled(t, f, p)
	requireUnmanaged(t, f, p)
}

func raceManualApprovals(t *testing.T, f *killFixture, p Principal,
	pending UnfreezeResult, one, two admin) {
	t.Helper()
	ctx := t.Context()
	type result struct {
		actor admin
		res   UnfreezeResult
		err   error
	}
	replies := make(chan result, 2)
	for _, a := range []admin{one, two} {
		go func() {
			res, err := f.sw.reviewedUnfreeze(ctx, unfreezeBy(p, a, "review complete"))
			replies <- result{a, res, err}
		}()
	}
	won, lost := <-replies, <-replies
	if won.err != nil {
		won, lost = lost, won
	}
	require.NoError(t, won.err)
	require.True(t, won.res.Applied && !won.res.Pending)
	require.Equal(t, pending.RequestID, won.res.RequestID)
	require.ErrorIs(t, lost.err, ErrNotFrozen)
	require.False(t, lost.res.Applied || lost.res.Pending)
	var approved int
	err := f.super.QueryRow(ctx, `SELECT approved_by_user FROM sage.guard_unfreeze_requests
		WHERE id = $1 AND status = 'applied' AND decided_at IS NOT NULL`,
		pending.RequestID).Scan(&approved)
	require.NoError(t, err)
	require.Equal(t, won.actor.id, approved)
	require.Equal(t, StatusActive, mustGet(t, f.store, p.ID).Status)
}
