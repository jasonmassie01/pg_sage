package agentguard

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

func freezeForReview(t *testing.T, f *killFixture, p Principal, a admin) UnfreezeResult {
	t.Helper()
	rep, err := f.sw.Kill(t.Context(), killPrincipal(p))
	require.NoError(t, err)
	require.True(t, rep.Verified)
	first, err := f.sw.reviewedUnfreeze(t.Context(), unfreezeBy(p, a, "isolated"))
	require.NoError(t, err)
	require.True(t, first.Pending && !first.Applied)
	require.Positive(t, first.RequestID)
	return first
}

func checkPendingReplaced(t *testing.T, f *killFixture, first, next UnfreezeResult,
	by admin, want string) {
	t.Helper()
	require.True(t, next.Pending && !next.Applied)
	require.Positive(t, next.RequestID)
	require.NotEqual(t, first.RequestID, next.RequestID)
	require.Equal(t, by.email, next.RequestedBy)
	var status string
	err := f.super.QueryRow(t.Context(), `SELECT status FROM sage.guard_unfreeze_requests
 WHERE id=$1 AND decided_at IS NOT NULL AND approved_by_user IS NULL`, first.RequestID).
		Scan(&status)
	require.NoError(t, err)
	require.Equal(t, want, status)
}

func TestUnfreeze_FirstReviewerLosesAuthority(t *testing.T) {
	for _, tc := range []struct{ name, sql string }{
		{"demoted", `UPDATE sage.users SET role='viewer' WHERE id=$1`},
		{"disabled", `UPDATE sage.users SET disabled_at=now() WHERE id=$1`},
		{"removed", `DELETE FROM sage.users WHERE id=$1`},
		{"reset", `UPDATE sage.users SET must_change_password=true WHERE id=$1`},
		{"replaced", `UPDATE sage.users SET created_at=clock_timestamp() WHERE id=$1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newKillFixture(t)
			p, _ := f.ensured(t)
			a, b := f.newAdmin(t), f.newAdmin(t)
			first := freezeForReview(t, f, p, a)
			tag, err := f.super.Exec(t.Context(), tc.sql, a.id)
			require.NoError(t, err)
			require.Equal(t, int64(1), tag.RowsAffected())
			f.rebuild(t)
			next, err := f.sw.reviewedUnfreeze(t.Context(), unfreezeBy(p, b, "check again"))
			require.NoError(t, err)
			checkPendingReplaced(t, f, first, next, b, "superseded")
			require.Equal(t, StatusFrozen, mustGet(t, f.store, p.ID).Status)
			requireManualRolesDisabled(t, f, p)
			done, err := f.sw.reviewedUnfreeze(t.Context(), unfreezeBy(p, f.newAdmin(t), "verified"))
			require.NoError(t, err)
			require.True(t, done.Applied && !done.Pending)
			require.Equal(t, next.RequestID, done.RequestID)
			require.Len(t, done.Clusters, 1)
			require.True(t, done.Clusters[0].Rotated)
		})
	}
}

func TestUnfreeze_CurrentReviewerMustStillBeAdmin(t *testing.T) {
	f := newKillFixture(t)
	p, _ := f.ensured(t)
	a, b := f.newAdmin(t), f.newAdmin(t)
	_, err := f.sw.Kill(t.Context(), killPrincipal(p))
	require.NoError(t, err)
	_, err = f.super.Exec(t.Context(), `UPDATE sage.users SET role='operator' WHERE id=$1`, b.id)
	require.NoError(t, err)
	deny := func() {
		result, err := f.sw.reviewedUnfreeze(t.Context(), unfreezeBy(p, b, "stale session"))
		require.ErrorIs(t, err, ErrApprovalRequired)
		require.False(t, result.Applied || result.Pending)
		require.Equal(t, StatusFrozen, mustGet(t, f.store, p.ID).Status)
		requireManualRolesDisabled(t, f, p)
	}
	deny()
	first, err := f.sw.reviewedUnfreeze(t.Context(), unfreezeBy(p, a, "review"))
	require.NoError(t, err)
	require.True(t, first.Pending)
	deny()
	f.cfg.SingleOperatorMode = true
	f.rebuild(t)
	deny()
}

func databaseReview(t *testing.T, f *killFixture, a, b admin) (ReleaseRequest, UnfreezeResult) {
	t.Helper()
	rep, err := f.sw.Kill(t.Context(), KillRequest{Scope: KillScopeDatabase, ID: f.db,
		Reason: "hold", Actor: a.email})
	require.NoError(t, err)
	require.True(t, rep.Verified)
	req := ReleaseRequest{Scope: KillScopeDatabase, Database: f.db, Reason: "check", Actor: a.email,
		ActorUserID: a.id}
	first, err := f.sw.reviewedRelease(t.Context(), req)
	require.NoError(t, err)
	require.True(t, first.Pending && !first.Applied)
	req.Actor, req.ActorUserID = b.email, b.id
	return req, first
}

func TestRelease_DisabledReviewerAfterRestart(t *testing.T) {
	f := newKillFixture(t)
	p, _ := f.ensured(t)
	a, b := f.newAdmin(t), f.newAdmin(t)
	req, first := databaseReview(t, f, a, b)
	_, err := f.super.Exec(t.Context(), `UPDATE sage.users SET disabled_at=now() WHERE id=$1`, a.id)
	require.NoError(t, err)
	f.rebuild(t)
	next, err := f.sw.reviewedRelease(t.Context(), req)
	require.NoError(t, err)
	checkPendingReplaced(t, f, first, next, b, "superseded")
	frozen, _, err := f.sw.Frozen(t.Context(), p.ID, f.db)
	require.NoError(t, err)
	require.True(t, frozen)
	c := f.newAdmin(t)
	req.Actor, req.ActorUserID = c.email, c.id
	done, err := f.sw.reviewedRelease(t.Context(), req)
	require.NoError(t, err)
	require.True(t, done.Applied && !done.Pending)
	require.Equal(t, next.RequestID, done.RequestID)
	frozen, _, err = f.sw.Frozen(t.Context(), p.ID, f.db)
	require.NoError(t, err)
	require.False(t, frozen)
}

// Simulate an approval blocked on the freeze. Expire it only after the second
// transaction has started. A transaction-start timestamp would still count it.
func TestRelease_ApprovalExpiresDuringLockWait(t *testing.T) {
	f := newKillFixture(t)
	a, b := f.newAdmin(t), f.newAdmin(t)
	req, first := databaseReview(t, f, a, b)
	req.ReviewKey = reviewByTarget(t, f.sw, "database", f.db).ReviewKey
	tx, err := f.super.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.Background()) }()
	_, err = tx.Exec(t.Context(), `SELECT id FROM sage.guard_freezes WHERE id=(
  SELECT freeze_id FROM sage.guard_unfreeze_requests WHERE id=$1) FOR UPDATE`, first.RequestID)
	require.NoError(t, err)
	type response struct {
		result UnfreezeResult
		err    error
	}
	done := make(chan response, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	go func() {
		result, err := f.sw.Release(ctx, req)
		done <- response{result, err}
	}()
	expireBlockedReview(t, tx, first.RequestID)
	require.NoError(t, tx.Commit(t.Context()))
	got := <-done
	require.ErrorIs(t, got.err, ErrReviewChanged)
	require.Equal(t, UnfreezeResult{}, got.result)
	require.Equal(t, first.RequestID, reviewPendingID(t, f, f.db))
	fresh, err := f.sw.reviewedRelease(ctx, req)
	require.NoError(t, err)
	checkPendingReplaced(t, f, first, fresh, b, "expired")
}

func waitForReviewLock(t *testing.T, tx pgx.Tx) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	for {
		var waiting bool
		err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity a
 WHERE pg_backend_pid()=ANY(pg_blocking_pids(a.pid)))`).Scan(&waiting)
		require.NoError(t, err)
		if waiting {
			return
		}
		// PostgreSQL can cache the activity snapshot for the transaction.
		_, err = tx.Exec(ctx, `SELECT pg_stat_clear_snapshot()`)
		require.NoError(t, err)
		time.Sleep(10 * time.Millisecond)
	}
}

func expireBlockedReview(t *testing.T, tx pgx.Tx, id int64) {
	t.Helper()
	waitForReviewLock(t, tx)
	tag, err := tx.Exec(t.Context(), `UPDATE sage.guard_unfreeze_requests
 SET expires_at=clock_timestamp()
 WHERE id=$1 AND status='pending'`, id)
	require.NoError(t, err)
	require.Equal(t, int64(1), tag.RowsAffected())
}

// Exercise the actual fleet release ledger without running a fleet kill on a
// server shared by other tests. The dedicated topology still owns the kill.
func TestRelease_StaleFleetQuorumCannotClearFlag(t *testing.T) {
	f := newKillFixture(t)
	ctx := t.Context()
	a, b, c := f.newAdmin(t), f.newAdmin(t), f.newAdmin(t)
	var id int64
	err := f.super.QueryRow(ctx, `INSERT INTO sage.guard_freezes(scope,target,reason,set_by)
 VALUES('fleet','','review fixture',$1) RETURNING id`, a.email).Scan(&id)
	require.NoError(t, err)
	vote := func(u admin) UnfreezeResult {
		got, err := f.sw.reviewedRelease(ctx, ReleaseRequest{Scope: KillScopeAll, Actor: u.email,
			ActorUserID: u.id, Reason: "checked"})
		require.NoError(t, err)
		return got
	}
	first := vote(a)
	require.True(t, first.Pending && !first.Applied)
	_, err = f.super.Exec(ctx, `UPDATE sage.users SET role='viewer' WHERE id=$1`, a.id)
	require.NoError(t, err)
	second := vote(b)
	checkPendingReplaced(t, f, first, second, b, "superseded")
	var open bool
	err = f.super.QueryRow(ctx, `SELECT cleared_at IS NULL FROM sage.guard_freezes WHERE id=$1`,
		id).Scan(&open)
	require.NoError(t, err)
	require.True(t, open)
	require.Equal(t, second, vote(b))
	out := vote(c)
	require.True(t, out.Applied && !out.Pending)
	require.Equal(t, second.RequestID, out.RequestID)
	var by string
	err = f.super.QueryRow(ctx, `SELECT cleared_by FROM sage.guard_freezes
 WHERE id=$1 AND cleared_at IS NOT NULL`, id).Scan(&by)
	require.NoError(t, err)
	require.Equal(t, c.email, by)
}

func TestRelease_ReviewerLockContentionFailsClosed(t *testing.T) {
	f := newKillFixture(t)
	a, b := f.newAdmin(t), f.newAdmin(t)
	req, first := databaseReview(t, f, a, b)
	f.cfg.LockTimeout = 150 * time.Millisecond
	f.rebuild(t)
	tx, err := f.super.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.Background()) }()
	_, err = tx.Exec(t.Context(), `UPDATE sage.users SET role='operator' WHERE id=$1`, a.id)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	got, err := f.sw.reviewedRelease(ctx, req)
	require.ErrorIs(t, err, ErrUnavailable)
	require.False(t, got.Applied || got.Pending)
	require.NoError(t, ctx.Err())
	require.NoError(t, tx.Commit(t.Context()))
	next, err := f.sw.reviewedRelease(t.Context(), req)
	require.NoError(t, err)
	checkPendingReplaced(t, f, first, next, b, "superseded")
}
