package agentguard

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// Membership is fixed by the two reviews. It is independent of enumeration
// order, process-local pool pointers and the state of an unrelated member.
func TestRelease_ReplacementIsANewDecision(t *testing.T) {
	f := newKillFixture(t)
	a, b, c := f.newAdmin(t), f.newAdmin(t), f.newAdmin(t)
	f.targets[0].DatabaseID = "11111111-1111-1111-1111-111111111111"
	req, first := databaseReview(t, f, a, b)
	f.targets[0].DatabaseID = "22222222-2222-2222-2222-222222222222"
	f.rebuild(t)
	next, err := f.sw.reviewedRelease(t.Context(), req)
	require.NoError(t, err)
	checkPendingReplaced(t, f, first, next, b, "superseded")
	f.targets = append(f.targets, KillTarget{Name: "sibling", DatabaseID: "new-member"})
	req.ActorUserID, req.Actor = c.id, c.email
	got, err := f.sw.reviewedRelease(t.Context(), req)
	require.NoError(t, err)
	require.True(t, got.Applied && !got.Pending)
	require.Equal(t, next.RequestID, got.RequestID)
}

func TestUnfreeze_SameNameNewClusterRegistration(t *testing.T) {
	f := newKillFixture(t)
	p, _ := f.ensured(t)
	a, b := f.newAdmin(t), f.newAdmin(t)
	f.targets[0].DatabaseID = "old"
	first := freezeForReview(t, f, p, a)
	f.targets[0].DatabaseID = "replacement"
	next, err := f.sw.reviewedUnfreeze(t.Context(), unfreezeBy(p, b, "check replacement"))
	require.NoError(t, err)
	checkPendingReplaced(t, f, first, next, b, "superseded")
	requireManualRolesDisabled(t, f, p)
	require.Equal(t, StatusFrozen, mustGet(t, f.store, p.ID).Status)
}

func TestRelease_ChangedFleetMembership(t *testing.T) {
	f := newKillFixture(t)
	a, b, c := f.newAdmin(t), f.newAdmin(t), f.newAdmin(t)
	_, err := f.super.Exec(t.Context(), `INSERT INTO sage.guard_freezes(scope,target,reason,set_by)
 VALUES('fleet','','review fixture',$1)`, a.email)
	require.NoError(t, err)
	vote := func(u admin) (UnfreezeResult, error) {
		return f.sw.reviewedRelease(t.Context(), ReleaseRequest{Scope: KillScopeAll,
			ActorUserID: u.id, Actor: u.email, Reason: "verify roster"})
	}
	f.targets = append(f.targets, KillTarget{Name: "sibling", DatabaseID: "sib", Pool: f.admin})
	first, err := vote(a)
	require.NoError(t, err)
	require.True(t, first.Pending)
	f.targets[0], f.targets[1] = f.targets[1], f.targets[0]
	repeated, err := vote(a)
	require.NoError(t, err)
	require.Equal(t, first, repeated)
	f.targets[0].Pool = nil
	held, err := vote(b)
	require.ErrorIs(t, err, ErrUnavailable)
	require.False(t, held.Applied || held.Pending)
	f.targets[0].Pool = f.admin
	repeated, err = vote(a)
	require.NoError(t, err)
	require.Equal(t, first, repeated)
	f.targets = f.targets[1:]
	next, err := vote(b)
	require.NoError(t, err)
	checkPendingReplaced(t, f, first, next, b, "superseded")
	done, err := vote(c)
	require.NoError(t, err)
	require.True(t, done.Applied && !done.Pending)
	require.Equal(t, next.RequestID, done.RequestID)
}

func TestRelease_MissingTargetCannotClear(t *testing.T) {
	f := newKillFixture(t)
	a, b := f.newAdmin(t), f.newAdmin(t)
	req, first := databaseReview(t, f, a, b)
	f.targets = nil
	held, err := f.sw.reviewedRelease(t.Context(), req)
	require.ErrorIs(t, err, ErrUnavailable)
	require.False(t, held.Applied || held.Pending)
	require.Equal(t, first.RequestID, reviewPendingID(t, f, req.Database))
}

func TestRelease_LegacyPendingReviewGrantsNoAuthority(t *testing.T) {
	f := newKillFixture(t)
	a, b := f.newAdmin(t), f.newAdmin(t)
	var first UnfreezeResult
	err := f.super.QueryRow(t.Context(), `WITH flag AS(
 INSERT INTO sage.guard_freezes(scope,target,reason,set_by)
 VALUES('database',$1,'legacy review',$2) RETURNING id)
 INSERT INTO sage.guard_unfreeze_requests(scope,target,freeze_id,requested_by,
 requested_by_user,reason,expires_at)
 SELECT 'database',$1,id,$2,$3,'legacy review',now()+interval '1 hour'
 FROM flag RETURNING id`, f.db, a.email, a.id).Scan(&first.RequestID)
	require.NoError(t, err)
	next, err := f.sw.reviewedRelease(t.Context(), ReleaseRequest{
		Scope: KillScopeDatabase, Database: f.db,
		Actor: b.email, ActorUserID: b.id, Reason: "fresh review"})
	require.NoError(t, err)
	checkPendingReplaced(t, f, first, next, b, "superseded")
}

func TestRelease_IgnoredLedgerTransitionCannotLiftFreeze(t *testing.T) {
	f := newKillFixture(t)
	ctx := t.Context()
	a, b := f.newAdmin(t), f.newAdmin(t)
	req, first := databaseReview(t, f, a, b)
	_, err := f.super.Exec(ctx, `CREATE FUNCTION sage.test_suppress_release()
 RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
 CREATE TRIGGER test_suppress_release BEFORE UPDATE ON sage.guard_unfreeze_requests
 FOR EACH ROW WHEN (NEW.status<>'pending') EXECUTE FUNCTION sage.test_suppress_release()`)
	require.NoError(t, err)
	defer func() {
		_, err := f.super.Exec(ctx, `DROP TRIGGER test_suppress_release ON sage.guard_unfreeze_requests;
 DROP FUNCTION sage.test_suppress_release()`)
		require.NoError(t, err)
	}()
	for _, change := range []bool{false, true} {
		if change {
			f.targets[0].DatabaseID = "replacement"
		}
		got, err := f.sw.reviewedRelease(ctx, req)
		require.ErrorContains(t, err, "not recorded")
		require.False(t, got.Applied || got.Pending)
		require.Equal(t, first.RequestID, reviewPendingID(t, f, req.Database))
		var held bool
		err = f.super.QueryRow(ctx, `SELECT EXISTS(SELECT FROM sage.guard_freezes WHERE
 scope='database' AND target=$1 AND cleared_at IS NULL)`, f.db).Scan(&held)
		require.NoError(t, err)
		require.True(t, held)
	}
}

func TestUnfreeze_SponsorCanStartANewExpiredReview(t *testing.T) {
	f := newKillFixture(t)
	p, _ := f.ensured(t)
	first := freezeForReview(t, f, p, f.newAdmin(t))
	_, err := f.super.Exec(t.Context(), `UPDATE sage.guard_unfreeze_requests
 SET expires_at=clock_timestamp() WHERE id=$1`, first.RequestID)
	require.NoError(t, err)
	sponsor := admin{id: *p.SponsorUserID, email: "sponsor@example.invalid"}
	second, err := f.sw.reviewedUnfreeze(t.Context(), unfreezeBy(p, sponsor, "fresh review"))
	require.NoError(t, err)
	checkPendingReplaced(t, f, first, second, sponsor, "expired")
	requireManualRolesDisabled(t, f, p)
}

func TestRelease_RosterAcquisitionFailureKeepsTheCausePrivate(t *testing.T) {
	f := newKillFixture(t)
	req, first := databaseReview(t, f, f.newAdmin(t), f.newAdmin(t))
	detached := errors.New("private target diagnostic")
	hold := func(want error) {
		t.Helper()
		got, err := f.sw.reviewedRelease(t.Context(), req)
		require.ErrorIs(t, err, ErrUnavailable)
		if want != nil {
			require.ErrorIs(t, err, want)
		}
		require.NotContains(t, err.Error(), detached.Error())
		require.Contains(t, err.Error(), "retry")
		require.Equal(t, UnfreezeResult{}, got)
		require.Equal(t, first.RequestID, reviewPendingID(t, f, req.Database))
	}
	f.sw.targets = func(context.Context) ([]KillTarget, error) { return nil, detached }
	hold(detached)
	f.rebuild(t)
	f.sw.reserve = func(context.Context, func([]ReleaseRegistration) error) error { return nil }
	hold(nil)
	f.sw.cfg.LockTimeout = 20 * time.Millisecond
	for _, deliverLate := range []bool{false, true} {
		f.sw.reserve = func(ctx context.Context, run func([]ReleaseRegistration) error) error {
			_, bounded := ctx.Deadline()
			require.True(t, bounded)
			<-ctx.Done()
			if deliverLate {
				return f.sw.fixedRoster(t.Context(), run)
			}
			return ctx.Err()
		}
		hold(context.DeadlineExceeded)
	}
	f.rebuild(t)
	got, err := f.sw.reviewedRelease(t.Context(), req)
	require.NoError(t, err)
	require.True(t, got.Applied && !got.Pending)
	require.Equal(t, first.RequestID, got.RequestID)
}
