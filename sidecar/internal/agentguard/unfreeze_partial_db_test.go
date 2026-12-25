package agentguard

import (
	"context"
	"testing"

	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// The request update succeeds, then the control transaction fails on COMMIT.
// For a managed principal, the separate role and action commits have already run.
func rejectReviewCommit(t *testing.T, f *killFixture) {
	t.Helper()
	_, err := f.super.Exec(t.Context(), `
 CREATE FUNCTION sage.test_guard_release_fail() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'guard release control commit rejected'; END $$;
 CREATE CONSTRAINT TRIGGER test_guard_release_fail
 AFTER UPDATE ON sage.guard_unfreeze_requests DEFERRABLE INITIALLY DEFERRED
 FOR EACH ROW WHEN (NEW.status='applied')
 EXECUTE FUNCTION sage.test_guard_release_fail()`)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := f.super.Exec(context.Background(),
			`DROP TRIGGER test_guard_release_fail ON sage.guard_unfreeze_requests;
 DROP FUNCTION sage.test_guard_release_fail()`)
		require.NoError(t, err)
	})
}

func TestRelease_RejectsUncommittedFlag(t *testing.T) {
	f := newKillFixture(t)
	p, _ := f.ensured(t)
	req, first := databaseReview(t, f, f.newAdmin(t), f.newAdmin(t))
	rejectReviewCommit(t, f)
	got, err := f.sw.reviewedRelease(t.Context(), req)
	require.ErrorContains(t, err, "guard release control commit rejected")
	require.False(t, got.Applied || got.Pending)
	require.Equal(t, first.RequestID, got.RequestID)
	frozen, _, err := f.sw.Frozen(t.Context(), p.ID, f.db)
	require.NoError(t, err)
	require.True(t, frozen)
}

func TestUnfreeze_RejectsUncommittedRecovery(t *testing.T) {
	f := newKillFixture(t)
	p, _ := f.ensured(t)
	first := freezeForReview(t, f, p, f.newAdmin(t))
	rejectReviewCommit(t, f)
	got, err := f.sw.reviewedUnfreeze(t.Context(), unfreezeBy(p, f.newAdmin(t), "reviewed"))
	require.ErrorContains(t, err, "guard release control commit rejected")
	require.False(t, got.Applied || got.Pending)
	require.ErrorContains(t, err, "unresolved")
	require.Equal(t, first.RequestID, got.RequestID)
	require.Len(t, got.Clusters, 1)
	require.True(t, got.Clusters[0].Rotated)
	require.Positive(t, got.Clusters[0].ActionID)
	requireRecontained(t, f, p, first)
}

func TestUnfreeze_ReceiptFailureRecontainsPhysicalRole(t *testing.T) {
	f := newKillFixture(t)
	p, _ := f.ensured(t)
	first := freezeForReview(t, f, p, f.newAdmin(t))
	_, err := f.super.Exec(t.Context(), `ALTER TABLE sage.action_log
 ADD CONSTRAINT test_refuse_unfreeze_receipt CHECK (action_type <> 'guard_unfreeze') NOT VALID`)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := f.super.Exec(context.Background(), `ALTER TABLE sage.action_log
 DROP CONSTRAINT test_refuse_unfreeze_receipt`)
		require.NoError(t, err)
	})
	got, err := f.sw.reviewedUnfreeze(t.Context(), unfreezeBy(p, f.newAdmin(t), "reviewed"))
	require.ErrorContains(t, err, "test_refuse_unfreeze_receipt")
	require.Equal(t, StatusFrozen, mustGet(t, f.store, p.ID).Status)
	requireManualRolesDisabled(t, f, p)
	require.False(t, got.Applied || got.Pending)
	require.ErrorContains(t, err, "unresolved")
	require.Equal(t, first.RequestID, got.RequestID)
	require.Len(t, got.Clusters, 1)
	require.True(t, got.Clusters[0].Rotated)
	require.Zero(t, got.Clusters[0].ActionID)
	requireRecontained(t, f, p, first)
}

func requireRecontained(t *testing.T, f *killFixture, p Principal, first UnfreezeResult) {
	t.Helper()
	require.Equal(t, StatusFrozen, mustGet(t, f.store, p.ID).Status)
	requireManualRolesDisabled(t, f, p)
	got, err := f.store.ClusterRolesOf(t.Context(), p.ID, f.cluster.Key)
	require.NoError(t, err)
	require.Equal(t, RoleStatusKilled, got.Status)
	var status string
	err = f.super.QueryRow(t.Context(), `SELECT status FROM sage.guard_unfreeze_requests
 WHERE id=$1`, first.RequestID).Scan(&status)
	require.NoError(t, err)
	require.Equal(t, "superseded", status)
	// A failed attempt cannot turn a retry from the same caller into immediate access.
	next, err := f.sw.reviewedUnfreeze(t.Context(), unfreezeBy(p, f.newAdmin(t), "new review"))
	require.NoError(t, err)
	require.True(t, next.Pending && !next.Applied)
	require.NotEqual(t, first.RequestID, next.RequestID)
}
