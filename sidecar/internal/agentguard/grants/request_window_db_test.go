package grants

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pg-sage/sidecar/internal/agentguard"
	"github.com/pg-sage/sidecar/internal/agentguard/decide"
	"github.com/pg-sage/sidecar/internal/agentguard/envbind"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// A transaction fixes PostgreSQL now(), so the approval, inbox and pending
// count checks below see exactly the same expiry cut-off without sleeping.
func TestRequestWindowEqualityExcludesExpiredApproval(t *testing.T) {
	f, x := unprovisionedGrantFixture(t)
	ctx := t.Context()
	tx, err := f.super.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	put := func(ttl time.Duration) Request {
		r, err := insertRequest(ctx, tx, f.target.ID, f.p.ID, f.capability("id"), RequestPending, ttl)
		require.NoError(t, err)
		require.Positive(t, r.ID)
		require.Equal(t, ttl, r.ExpiresAt.Sub(r.RequestedAt))
		return r
	}
	expired := put(0)
	first, last := put(time.Minute), put(time.Hour)
	n, err := CountPendingRequests(ctx, tx, f.p.ID)
	require.NoError(t, err)
	require.Equal(t, 2, n)
	inbox, err := ListPendingRequests(ctx, tx, 1)
	require.NoError(t, err)
	require.Len(t, inbox, 1)
	require.Equal(t, first.ID, inbox[0].ID)
	inbox, err = ListPendingRequests(ctx, tx, MaxPendingRequests+1)
	require.NoError(t, err)
	require.Len(t, inbox, 2)
	require.Equal(t, last.ID, inbox[1].ID)
	out, err := claimRequest(ctx, tx, f.p.ID, expired.ID, RequestApproved, *f.p.SponsorUserID)
	require.ErrorIs(t, err, ErrRequestNotPending)
	require.Equal(t, RequestExpired, out.Status)
	require.Nil(t, out.DecidedAt)
	require.Nil(t, out.DecidedBy)
	require.NoError(t, tx.Commit(ctx))
	got, err := GetRequest(ctx, f.super, expired.ID)
	require.NoError(t, err)
	require.Equal(t, expired.ID, got.ID)
	require.Equal(t, RequestExpired, got.Status)
	require.Empty(t, got.GrantIDs)
	checkNoGrantEffects(t, f, x)
}

func TestRequestWindowDenyRetainsOnlyOriginalPrincipal(t *testing.T) {
	f, x := unprovisionedGrantFixture(t)
	ctx, user := t.Context(), *f.p.SponsorUserID
	s := f.service(allow())
	in := f.capability("id")
	in.TaskID = "investigation-9"
	q, err := s.RequestCapability(ctx, f.p.ID, in)
	require.NoError(t, err)
	require.Equal(t, VerdictQueueApproval, q.Verdict)
	require.NotNil(t, q.ExpiresAt)
	hash := reviewHash(t, f, q.RequestID)
	other, err := agentguard.NewID()
	require.NoError(t, err)
	_, err = s.Deny(ctx, f.db, other, q.RequestID, user, hash)
	require.ErrorIs(t, err, agentguard.ErrNotFound)
	_, err = s.Deny(ctx, f.db, f.p.ID, q.RequestID, 0, hash)
	require.ErrorIs(t, err, agentguard.ErrApprovalRequired)
	_, err = s.Deny(ctx, "other", f.p.ID, q.RequestID, user, hash)
	require.ErrorIs(t, err, envbind.ErrUnknownDatabase)
	checkSingleDenial(t, f, s, q.RequestID)
	filter := RequestFilter{PrincipalID: f.p.ID, Status: RequestDenied, Limit: 1}
	page, err := s.Requests(ctx, f.db, filter)
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	got := page.Items[0]
	require.Equal(t, q.RequestID, got.ID)
	require.Equal(t, RequestDenied, got.Status)
	require.Equal(t, in.TaskID, got.TaskID)
	require.Equal(t, f.p.ID, got.PrincipalID)
	require.Equal(t, &user, got.DecidedBy)
	require.NotNil(t, got.DecidedAt)
	out, err := s.Approve(ctx, f.db, f.p.ID, q.RequestID, user, hash)
	require.ErrorIs(t, err, ErrRequestNotPending)
	require.Equal(t, GrantResult{}, out)
	inbox, err := ListPendingRequests(ctx, f.super, 0)
	require.NoError(t, err)
	require.Equal(t, []Request{}, inbox)
	checkNoGrantEffects(t, f, x)
}

func checkSingleDenial(t *testing.T, f *fixture, s *Service, id int64) {
	t.Helper()
	var wg sync.WaitGroup
	var errs [2]error
	var results [2]Request
	hash := reviewHash(t, f, id)
	for i := range errs {
		wg.Go(func() {
			results[i], errs[i] = s.Deny(t.Context(), f.db, f.p.ID, id, *f.p.SponsorUserID, hash)
		})
	}
	wg.Wait()
	winner := 0
	if errs[0] != nil {
		winner = 1
	}
	require.NoError(t, errs[winner])
	require.Equal(t, id, results[winner].ID)
	require.Equal(t, RequestDenied, results[winner].Status)
	require.ErrorIs(t, errs[1-winner], ErrRequestNotPending)
	require.Zero(t, results[1-winner].ID)
}

func TestRequestWindowObservationNeverReachesTheInbox(t *testing.T) {
	f, x := unprovisionedGrantFixture(t)
	ctx := t.Context()
	d := &fakeDecider{verdict: decide.Verdict{Allowed: true, MaxLevel: 1}}
	s := f.service(d)
	s.RequestTTL = 0
	recorded, err := s.RequestCapability(ctx, f.p.ID, f.capability("id"))
	require.NoError(t, err)
	require.Equal(t, VerdictObserveOnly, recorded.Verdict)
	require.Positive(t, recorded.RequestID)
	require.Nil(t, recorded.ExpiresAt)
	require.Empty(t, recorded.ApprovalURL)
	_, err = s.Approve(ctx, f.db, f.p.ID, recorded.RequestID, *f.p.SponsorUserID,
		reviewHash(t, f, recorded.RequestID))
	require.ErrorIs(t, err, ErrRequestNotPending)
	d.verdict = decide.Verdict{Park: true, Reason: decide.ReasonRate, RetryAfter: time.Minute}
	parked, err := s.RequestCapability(ctx, f.p.ID, f.capability("amount"))
	require.NoError(t, err)
	require.Equal(t, VerdictPark, parked.Verdict)
	require.Zero(t, parked.RequestID)
	require.Equal(t, 60, parked.RetryAfterSeconds)
	d.verdict = allow().verdict
	waiting, err := s.RequestCapability(ctx, f.p.ID, f.capability("amount"))
	require.NoError(t, err)
	require.Equal(t, VerdictQueueApproval, waiting.Verdict)
	filter := RequestFilter{PrincipalID: f.p.ID, Limit: 1}
	page, err := s.Requests(ctx, f.db, filter)
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, waiting.RequestID, page.Items[0].ID)
	require.Equal(t, DefaultRequestTTL, page.Items[0].ExpiresAt.Sub(page.Items[0].RequestedAt))
	require.Equal(t, itoa(waiting.RequestID), page.NextCursor)
	filter.Cursor = page.NextCursor
	last, err := s.Requests(ctx, f.db, filter)
	require.NoError(t, err)
	require.Len(t, last.Items, 1)
	require.Equal(t, recorded.RequestID, last.Items[0].ID)
	require.Equal(t, RequestRecorded, last.Items[0].Status)
	require.Empty(t, last.NextCursor)
	checkNoGrantEffects(t, f, x)
}

// A missing registry is a failed read, never a clean bill of health.
func TestRequestWindowRegistryErrorsReachCallers(t *testing.T) {
	f, x := unprovisionedGrantFixture(t)
	ctx := t.Context()
	tx, err := f.super.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	_, err = tx.Exec(ctx, "ALTER TABLE sage.guard_grant_requests RENAME TO requests_unavailable")
	require.NoError(t, err)
	inbox, err := ListPendingRequests(ctx, tx, MaxPendingRequests)
	var pg *pgconn.PgError
	require.True(t, errors.As(err, &pg), "wanted a database error, got %v", err)
	require.Equal(t, "42P01", pg.Code)
	require.Nil(t, inbox)
	require.NoError(t, tx.Rollback(ctx))
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	n, err := CountPendingRequests(stopped, f.super, f.p.ID)
	require.ErrorIs(t, err, context.Canceled)
	require.Zero(t, n)
	c := f.checker()
	ok, err := c.LeaseActive(stopped, f.p.ID, "1", f.db)
	require.ErrorIs(t, err, context.Canceled)
	require.False(t, ok)
	report, err := f.manager.ExpireDue(stopped, f.target, Fence{}, 1)
	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, report.Revoked)
	require.Empty(t, report.Failed)
	checkNoGrantEffects(t, f, x)
}
