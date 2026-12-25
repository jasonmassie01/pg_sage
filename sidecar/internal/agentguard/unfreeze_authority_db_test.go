package agentguard

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// A second pool may point at the same physical database. Holding its only
// connection must not strand the control transaction or leak a reader lock.
func TestRelease_SplitPoolBusyAndCancelled(t *testing.T) {
	f := newKillFixture(t)
	a, b := f.newAdmin(t), f.newAdmin(t)
	req, first := databaseReview(t, f, a, b)
	cfg := f.super.Config()
	cfg.MaxConns = 1
	users, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(users.Close)
	req.Session = &ReleaseSession{Users: users}
	err = f.super.QueryRow(t.Context(), `SELECT email,created_at FROM sage.users WHERE id=$1`,
		b.id).Scan(&req.Actor, &req.Session.CreatedAt)
	require.NoError(t, err)
	_, err = f.super.Exec(t.Context(), `UPDATE sage.guard_unfreeze_requests r
 SET requested_by=u.email FROM sage.users u WHERE r.id=$1 AND u.id=r.requested_by_user`,
		first.RequestID)
	require.NoError(t, err)
	f.cfg.LockTimeout = 150 * time.Millisecond
	f.rebuild(t)
	held, err := users.Acquire(t.Context())
	require.NoError(t, err)
	defer held.Release()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	got, err := f.sw.reviewedRelease(ctx, req)
	require.ErrorIs(t, err, ErrUnavailable)
	require.NoError(t, ctx.Err())
	require.False(t, got.Applied || got.Pending)
	held.Release()
	cancelled, stop := context.WithCancel(ctx)
	stop()
	got, err = f.sw.reviewedRelease(cancelled, req)
	require.Error(t, err)
	require.False(t, got.Applied || got.Pending)
	got, err = f.sw.reviewedRelease(ctx, req)
	require.NoError(t, err)
	require.True(t, got.Applied && !got.Pending)
	require.Equal(t, first.RequestID, got.RequestID)
	require.NoError(t, users.Ping(ctx))
}

func TestRelease_ServerMustSupplyCurrentAuthority(t *testing.T) {
	f := newKillFixture(t)
	a, b := f.newAdmin(t), f.newAdmin(t)
	req, first := databaseReview(t, f, a, b)
	req.Session = &ReleaseSession{}
	got, err := f.sw.reviewedRelease(t.Context(), req)
	require.ErrorIs(t, err, ErrUnavailable)
	require.False(t, got.Applied || got.Pending)
	req.Session.Users = f.super
	err = f.super.QueryRow(t.Context(), `SELECT email FROM sage.users WHERE id=$1`, b.id).
		Scan(&req.Actor)
	require.NoError(t, err)
	req.Session.CreatedAt = time.Unix(1, 0)
	got, err = f.sw.reviewedRelease(t.Context(), req)
	require.ErrorIs(t, err, ErrApprovalRequired)
	require.False(t, got.Applied || got.Pending)
	require.Equal(t, first.RequestID, reviewPendingID(t, f, req.Database))
}

func reviewPendingID(t *testing.T, f *killFixture, name string) int64 {
	t.Helper()
	var id int64
	err := f.super.QueryRow(t.Context(), `SELECT id FROM sage.guard_unfreeze_requests
 WHERE scope='database' AND target=$1 AND status='pending'`, name).Scan(&id)
	require.NoError(t, err)
	return id
}

func TestUnfreeze_OnlyTargetConnectionCannotHoldTwoTransactions(t *testing.T) {
	f := newKillFixture(t)
	p, _ := f.ensured(t)
	first := freezeForReview(t, f, p, f.newAdmin(t))
	b := f.newAdmin(t)
	cfg := f.admin.Config()
	cfg.MaxConns = 1
	only, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(only.Close)
	f.targets[0].Pool = only
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	got, err := f.sw.reviewedUnfreeze(ctx, unfreezeBy(p, b, "review"))
	require.ErrorIs(t, err, ErrUnavailable)
	require.NoError(t, ctx.Err())
	require.False(t, got.Applied || got.Pending || got.Unresolved)
	requireManualRolesDisabled(t, f, p)
	f.targets[0].Pool = f.admin
	done, err := f.sw.reviewedUnfreeze(t.Context(), unfreezeBy(p, b, "review"))
	require.NoError(t, err)
	require.True(t, done.Applied && !done.Pending)
	require.Equal(t, first.RequestID, done.RequestID)
}
