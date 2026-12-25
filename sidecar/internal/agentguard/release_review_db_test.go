package agentguard

import (
	"context"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

func reviewByTarget(t *testing.T, s *Switch, scope, target string) ListedFreeze {
	t.Helper()
	list, err := s.OpenFreeze(t.Context(), scope, target)
	require.NoError(t, err)
	require.Len(t, list.Items, 1)
	require.False(t, list.Truncated)
	row := list.Items[0]
	require.Equal(t, target, row.Target)
	require.Equal(t, scope, row.Scope)
	require.Len(t, row.ReviewKey, 64)
	return row
}

func TestUnfreeze_ReviewVersionPinsTheDisplayedPrincipal(t *testing.T) {
	f := newKillFixture(t)
	p, _ := f.ensured(t)
	a, b := f.newAdmin(t), f.newAdmin(t)
	ctx := t.Context()
	first := freezeForReview(t, f, p, a)
	old := reviewByTarget(t, f.sw, "principal", p.ID)
	require.Equal(t, first.RequestID, old.PendingRelease.RequestID)
	req := unfreezeBy(p, b, "approve")
	since := time.Now().Add(-time.Second)
	deny := func() {
		t.Helper()
		res, err := f.sw.Unfreeze(ctx, req)
		require.ErrorIs(t, err, ErrReviewChanged)
		require.Equal(t, UnfreezeResult{}, res)
		require.Equal(t, 0, f.actionCount(t, "guard_unfreeze", p, since))
		require.Equal(t, StatusFrozen, mustGet(t, f.store, p.ID).Status)
		requireManualRolesDisabled(t, f, p)
	}
	deny()
	req.ReviewKey = old.ReviewKey
	f.targets[0].DatabaseID = "other"
	deny()
	replacement := reviewByTarget(t, f.sw, "principal", p.ID)
	require.Nil(t, replacement.PendingRelease)
	require.NotEqual(t, old.ReviewKey, replacement.ReviewKey)
	req.ReviewKey = replacement.ReviewKey
	next, err := f.sw.Unfreeze(ctx, req)
	require.NoError(t, err)
	checkPendingReplaced(t, f, first, next, b, "superseded")
	deny()
	req = unfreezeBy(p, a, "fresh")
	req.ReviewKey = reviewByTarget(t, f.sw, "principal", p.ID).ReviewKey
	done, err := f.sw.Unfreeze(ctx, req)
	require.NoError(t, err)
	require.True(t, done.Applied && !done.Pending)
	require.Equal(t, next.RequestID, done.RequestID)
	require.Equal(t, 1, f.actionCount(t, "guard_unfreeze", p, since))
}

func TestUnfreeze_ReviewVersionPinsRepeatedOperatorFreeze(t *testing.T) {
	f := newKillFixture(t)
	p, _ := f.ensured(t)
	a := f.newAdmin(t)
	ctx := t.Context()
	hold := func(reason string) ListedFreeze {
		t.Helper()
		rep, err := f.sw.Freeze(ctx, FreezeRequest{PrincipalID: p.ID, Reason: reason, Actor: a.email})
		require.NoError(t, err)
		require.True(t, rep.Verified)
		row := reviewByTarget(t, f.sw, "principal", p.ID)
		require.Equal(t, "freeze: "+reason, row.Reason)
		return row
	}
	first := hold("waiting for evidence")
	second := hold("new incident")
	require.Equal(t, first.ID, second.ID)
	require.True(t, second.SetAt.After(first.SetAt))
	require.NotEqual(t, first.ReviewKey, second.ReviewKey)
	req := unfreezeBy(p, a, "reviewed")
	for _, key := range []string{"", first.ReviewKey} {
		req.ReviewKey = key
		got, err := f.sw.Unfreeze(ctx, req)
		require.ErrorIs(t, err, ErrReviewChanged)
		require.Equal(t, UnfreezeResult{}, got)
		requireManualRolesDisabled(t, f, p)
	}
	req.ReviewKey = second.ReviewKey
	got, err := f.sw.Unfreeze(ctx, req)
	require.NoError(t, err)
	require.True(t, got.Applied)
	require.Equal(t, 1, got.Quorum)
}

func TestRelease_ReviewVersionExpiresAndNeverStartsAnImplicitVote(t *testing.T) {
	f := newKillFixture(t)
	a, b := f.newAdmin(t), f.newAdmin(t)
	req, first := databaseReview(t, f, a, b)
	old := reviewByTarget(t, f.sw, "database", f.db)
	require.Equal(t, first.RequestID, old.PendingRelease.RequestID)
	for _, key := range []string{"", "x"} {
		req.ReviewKey = key
		got, err := f.sw.Release(t.Context(), req)
		require.ErrorIs(t, err, ErrReviewChanged)
		require.Equal(t, UnfreezeResult{}, got)
	}
	tag, err := f.super.Exec(t.Context(), `UPDATE sage.guard_unfreeze_requests
 SET expires_at=clock_timestamp() WHERE id=$1`, first.RequestID)
	require.NoError(t, err)
	require.Equal(t, int64(1), tag.RowsAffected())
	req.ReviewKey = old.ReviewKey
	got, err := f.sw.Release(t.Context(), req)
	require.ErrorIs(t, err, ErrReviewChanged)
	require.Equal(t, UnfreezeResult{}, got)
	require.Equal(t, first.RequestID, reviewPendingID(t, f, f.db))
	newer := reviewByTarget(t, f.sw, "database", f.db)
	require.Nil(t, newer.PendingRelease)
	require.NotEqual(t, old.ReviewKey, newer.ReviewKey)
	req.ReviewKey = newer.ReviewKey
	fresh, err := f.sw.Release(t.Context(), req)
	require.NoError(t, err)
	checkPendingReplaced(t, f, first, fresh, b, "expired")
}

func TestRelease_ReviewVersionRejectsRewrittenFlagAfterLockWait(t *testing.T) {
	f := newKillFixture(t)
	req, first := databaseReview(t, f, f.newAdmin(t), f.newAdmin(t))
	req.ReviewKey = reviewByTarget(t, f.sw, "database", f.db).ReviewKey
	tx, err := f.super.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.Background()) }()
	_, err = tx.Exec(t.Context(), `UPDATE sage.guard_freezes SET reason='another incident'
 WHERE id=(SELECT freeze_id FROM sage.guard_unfreeze_requests WHERE id=$1)`, first.RequestID)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() {
		_, err := f.sw.Release(t.Context(), req)
		done <- err
	}()
	waitForReviewLock(t, tx)
	require.NoError(t, tx.Commit(t.Context()))
	require.ErrorIs(t, <-done, ErrReviewChanged)
	require.Equal(t, first.RequestID, reviewPendingID(t, f, f.db))
	latest := reviewByTarget(t, f.sw, "database", f.db)
	require.NotEqual(t, req.ReviewKey, latest.ReviewKey)
	require.Nil(t, latest.PendingRelease)
	require.Equal(t, "another incident", latest.Reason)
}
