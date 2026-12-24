package agentguard

import (
	"context"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// A principal row lock separates the display and preflight from the
// authoritative read. An old plan must never upsert a retired role as active.
func TestUnfreeze_ReviewRejectsRetirementWhileWaiting(t *testing.T) {
	f := newKillFixture(t)
	p, _ := f.ensured(t)
	first := freezeForReview(t, f, p, f.newAdmin(t))
	req := unfreezeBy(p, f.newAdmin(t), "approve")
	req.ReviewKey = reviewByTarget(t, f.sw, "principal", p.ID).ReviewKey
	ctx := t.Context()
	tx, err := f.super.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.Background()) }()
	_, err = tx.Exec(ctx, `SELECT id FROM sage.guard_principals WHERE id=$1 FOR UPDATE`, p.ID)
	require.NoError(t, err)
	type outcome struct {
		result UnfreezeResult
		err    error
	}
	done := make(chan outcome, 1)
	since := time.Now().Add(-time.Second)
	go func() {
		res, err := f.sw.Unfreeze(ctx, req)
		done <- outcome{res, err}
	}()
	waitForReviewLock(t, tx)
	tag, err := tx.Exec(ctx, `UPDATE sage.guard_cluster_roles SET status='retired'
 WHERE principal_id=$1 AND cluster_key=$2`, p.ID, f.cluster.Key)
	require.NoError(t, err)
	require.Equal(t, int64(1), tag.RowsAffected())
	require.NoError(t, tx.Commit(ctx))
	got := <-done
	row, err := f.store.ClusterRolesOf(ctx, p.ID, f.cluster.Key)
	require.NoError(t, err)
	require.NotNil(t, row)
	require.Equal(t, RoleStatusRetired, row.Status)
	require.ErrorIs(t, got.err, ErrReviewChanged)
	require.Equal(t, UnfreezeResult{}, got.result)
	require.Equal(t, 0, f.actionCount(t, "guard_unfreeze", p, since))
	require.Equal(t, StatusFrozen, mustGet(t, f.store, p.ID).Status)
	requireManualRolesDisabled(t, f, p)
	current := reviewByTarget(t, f.sw, "principal", p.ID)
	require.NotEqual(t, req.ReviewKey, current.ReviewKey)
	require.Nil(t, current.PendingRelease)
	var status string
	err = f.super.QueryRow(ctx, `SELECT status FROM sage.guard_unfreeze_requests
 WHERE id=$1`, first.RequestID).Scan(&status)
	require.NoError(t, err)
	require.Equal(t, "pending", status)
}

func TestUnfreeze_ReviewNeverClaimsAnUnrecordedCredential(t *testing.T) {
	f := newKillFixture(t)
	p, _ := f.ensured(t)
	first := freezeForReview(t, f, p, f.newAdmin(t))
	req := unfreezeBy(p, f.newAdmin(t), "approve")
	req.ReviewKey = reviewByTarget(t, f.sw, "principal", p.ID).ReviewKey
	ctx := t.Context()
	_, err := f.super.Exec(ctx, `CREATE FUNCTION sage.test_skip_credential() RETURNS trigger
 LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
 CREATE TRIGGER test_skip_credential BEFORE UPDATE ON sage.guard_cluster_roles
 FOR EACH ROW WHEN (NEW.status='active') EXECUTE FUNCTION sage.test_skip_credential()`)
	require.NoError(t, err)
	defer func() {
		_, err := f.super.Exec(ctx, `DROP TRIGGER test_skip_credential ON sage.guard_cluster_roles;
  DROP FUNCTION sage.test_skip_credential()`)
		require.NoError(t, err)
	}()
	got, err := f.sw.Unfreeze(ctx, req)
	require.Error(t, err)
	require.ErrorContains(t, err, "credential")
	require.True(t, got.Unresolved && got.Recontained)
	require.False(t, got.Applied || got.Pending)
	require.Equal(t, first.RequestID, got.RequestID)
	require.Len(t, got.Clusters, 1)
	require.True(t, got.Clusters[0].Rotated)
	requireRecontained(t, f, p, first)
}

func TestUnfreeze_ReviewVerifiesAcknowledgedCredential(t *testing.T) {
	f := newKillFixture(t)
	p, _ := f.ensured(t)
	first := freezeForReview(t, f, p, f.newAdmin(t))
	req := unfreezeBy(p, f.newAdmin(t), "confirm current freeze")
	req.ReviewKey = reviewByTarget(t, f.sw, "principal", p.ID).ReviewKey
	ctx := t.Context()
	// This reports one affected row, but deliberately keeps the old value.
	_, err := f.super.Exec(ctx, `CREATE FUNCTION sage.test_keep_credential() RETURNS trigger
 LANGUAGE plpgsql AS $$ BEGIN NEW.broker_secret_ct:=OLD.broker_secret_ct; RETURN NEW; END $$;
 CREATE TRIGGER test_keep_credential BEFORE UPDATE ON sage.guard_cluster_roles
 FOR EACH ROW WHEN (NEW.status='active') EXECUTE FUNCTION sage.test_keep_credential()`)
	require.NoError(t, err)
	defer func() {
		_, err := f.super.Exec(ctx, `DROP TRIGGER test_keep_credential ON sage.guard_cluster_roles;
  DROP FUNCTION sage.test_keep_credential()`)
		require.NoError(t, err)
	}()
	got, err := f.sw.Unfreeze(ctx, req)
	require.ErrorContains(t, err, "credential")
	require.True(t, got.Unresolved && got.Recontained)
	require.False(t, got.Applied || got.Pending)
	require.Equal(t, first.RequestID, got.RequestID)
	require.Len(t, got.Clusters, 1)
	require.True(t, got.Clusters[0].Rotated)
	requireRecontained(t, f, p, first)
}
