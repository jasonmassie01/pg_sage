package agentguard

import (
	"context"
	"testing"

	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// Affected rows alone are insufficient. PostgreSQL counts a trigger that
// returns OLD even though the requested change did not occur.
func keepReleaseState(t *testing.T, f *killFixture, sql string) {
	t.Helper()
	const keep = `CREATE FUNCTION sage.test_keep_release_state()
 RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN OLD; END $$;`
	_, err := f.super.Exec(t.Context(), keep+sql)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := f.super.Exec(context.Background(),
			`DROP FUNCTION sage.test_keep_release_state() CASCADE`)
		require.NoError(t, err)
	})
}

func TestRelease_AcknowledgesEachTransition(t *testing.T) {
	tests := []struct {
		name, sql string
		replace   bool
	}{
		{"held", `CREATE TRIGGER keep_flag BEFORE UPDATE ON sage.guard_freezes
            FOR EACH ROW WHEN (NEW.cleared_at IS NOT NULL)
            EXECUTE FUNCTION sage.test_keep_release_state()`, false},
		{"pending", `CREATE TRIGGER keep_vote BEFORE UPDATE ON sage.guard_unfreeze_requests
            FOR EACH ROW WHEN (NEW.status='applied')
            EXECUTE FUNCTION sage.test_keep_release_state()`, false},
		{"moved", `CREATE TRIGGER keep_old_vote BEFORE UPDATE ON sage.guard_unfreeze_requests
            FOR EACH ROW WHEN (NEW.status='superseded')
            EXECUTE FUNCTION sage.test_keep_release_state()`, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newKillFixture(t)
			req, first := databaseReview(t, f, f.newAdmin(t), f.newAdmin(t))
			keepReleaseState(t, f, tc.sql)
			if tc.replace {
				f.targets[0].DatabaseID = "moved"
			}
			res, err := f.sw.reviewedRelease(t.Context(), req)
			require.ErrorContains(t, err, "not recorded")
			require.False(t, res.Applied || res.Pending)
			require.Equal(t, first.RequestID, reviewPendingID(t, f, req.Database))
			var held bool
			err = f.super.QueryRow(t.Context(), `SELECT EXISTS(SELECT FROM sage.guard_freezes
 WHERE scope='database' AND target=$1 AND cleared_at IS NULL)`, f.db).Scan(&held)
			require.NoError(t, err)
			require.True(t, held)
		})
	}
}

func TestUnfreeze_AcknowledgesActivation(t *testing.T) {
	f := newKillFixture(t)
	p, _ := f.ensured(t)
	first := freezeForReview(t, f, p, f.newAdmin(t))
	req := unfreezeBy(p, f.newAdmin(t), "current review")
	keepReleaseState(t, f, `CREATE TRIGGER keep_frozen BEFORE UPDATE ON sage.guard_principals
 FOR EACH ROW WHEN (NEW.status='active') EXECUTE FUNCTION sage.test_keep_release_state()`)
	got, err := f.sw.reviewedUnfreeze(t.Context(), req)
	require.ErrorContains(t, err, "not recorded")
	require.True(t, got.Unresolved && got.Recontained)
	require.False(t, got.Applied || got.Pending)
	require.Equal(t, first.RequestID, got.RequestID)
	requireRecontained(t, f, p, first)
}

func TestRelease_ConfirmsPendingRequest(t *testing.T) {
	f := newKillFixture(t)
	a := f.newAdmin(t)
	ctx := t.Context()
	rep, err := f.sw.Kill(ctx, KillRequest{
		Scope: KillScopeDatabase, ID: f.db, Reason: "hold", Actor: a.email})
	require.NoError(t, err)
	require.True(t, rep.Verified)
	_, err = f.super.Exec(ctx, `CREATE FUNCTION sage.test_unlink_vote() RETURNS trigger
 LANGUAGE plpgsql AS $$ BEGIN NEW.review_scope:=NULL; RETURN NEW; END $$;
 CREATE TRIGGER test_unlink_vote BEFORE INSERT ON sage.guard_unfreeze_requests
 FOR EACH ROW EXECUTE FUNCTION sage.test_unlink_vote()`)
	require.NoError(t, err)
	defer func() {
		_, err := f.super.Exec(ctx, "DROP FUNCTION sage.test_unlink_vote() CASCADE")
		require.NoError(t, err)
	}()
	req := ReleaseRequest{Scope: KillScopeDatabase, Database: f.db, Reason: "first review",
		Actor: a.email, ActorUserID: a.id}
	res, err := f.sw.reviewedRelease(ctx, req)
	require.ErrorContains(t, err, "not recorded")
	require.False(t, res.Pending || res.Applied)
	current := reviewByTarget(t, f.sw, "database", f.db)
	require.Nil(t, current.PendingRelease)
	var n int
	err = f.super.QueryRow(ctx, `SELECT count(*) FROM sage.guard_unfreeze_requests
 WHERE freeze_id=$1`, current.ID).Scan(&n)
	require.NoError(t, err)
	require.Equal(t, 0, n)
}
