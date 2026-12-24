package grants

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentguard"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

func reviewHash(t *testing.T, f *fixture, id int64) string {
	t.Helper()
	r, err := GetRequest(t.Context(), f.super, id)
	require.NoError(t, err)
	require.Equal(t, id, r.ID)
	return r.Hash()
}

func TestRequestHashBindsOnlyReviewedFields(t *testing.T) {
	r := Request{DatabaseID: "db1", ID: 5, PrincipalID: "agent", Capability: "read",
		Objects: []ObjectRequest{{Object: "public.products"}}, DurationMinutes: 60, Reason: "debug"}
	wire := `["db1",5,"agent","read",[{"object":"public.products"}],60,"debug"]`
	want := sha256.Sum256([]byte(wire))
	require.Equal(t, hex.EncodeToString(want[:]), r.Hash())
	after := r
	after.Status = RequestApproved
	require.Equal(t, r.Hash(), after.Hash())
	for _, change := range []func(*Request){
		func(c *Request) { c.ID++ },
		func(c *Request) { c.DatabaseID = "db2" },
		func(c *Request) { c.PrincipalID = "other" },
		func(c *Request) { c.Capability = "write" },
		func(c *Request) { c.Objects = nil },
		func(c *Request) { c.DurationMinutes++ },
		func(c *Request) { c.Reason = "" },
	} {
		changed := r
		change(&changed)
		if r.Hash() == changed.Hash() {
			t.Fatalf("review hash did not bind %+v", changed)
		}
	}
}

func TestReviewedGrantRefusesAnotherDatabaseAndChangedContent(t *testing.T) {
	f := newFixture(t)
	ctx, user := t.Context(), *f.p.SponsorUserID
	s := f.service(allow())
	q, err := s.RequestCapability(ctx, f.p.ID, f.capability("id"))
	require.NoError(t, err)
	page, err := s.Requests(ctx, f.db, RequestFilter{PrincipalID: f.p.ID, Limit: 10})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	r := page.Items[0]
	require.Equal(t, q.RequestID, r.ID)
	require.Equal(t, r.Hash(), r.RequestHash)
	other := r
	other.DatabaseID = "00000000-0000-0000-0000-000000000021"
	_, err = s.Approve(ctx, f.db, f.p.ID, r.ID, user, other.Hash())
	require.ErrorIs(t, err, ErrRequestChanged)
	_, err = s.Deny(ctx, f.db, f.p.ID, r.ID, user, "")
	require.ErrorIs(t, err, agentguard.ErrInvalid)
	_, err = f.super.Exec(ctx,
		`UPDATE sage.guard_grant_requests SET reason = $1 WHERE id = $2`, "new request", r.ID)
	require.NoError(t, err)
	_, err = s.Deny(ctx, f.db, f.p.ID, r.ID, user, r.RequestHash)
	require.ErrorIs(t, err, ErrRequestChanged)
	_, err = s.Approve(ctx, f.db, f.p.ID, r.ID, user, r.RequestHash)
	require.ErrorIs(t, err, ErrRequestChanged)
	got, err := GetRequest(ctx, f.super, r.ID)
	require.NoError(t, err)
	require.Equal(t, RequestPending, got.Status)
	require.Nil(t, got.DecidedBy)
	require.Empty(t, got.GrantIDs)
	require.False(t, f.can(t, f.p.BrokerRole(), "id"))
	out, err := s.Deny(ctx, f.db, f.p.ID, got.ID, user, got.RequestHash)
	require.NoError(t, err)
	require.Equal(t, RequestDenied, out.Status)
}
