package agentguard

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// No shared state. The command-package probe checks concurrent publication.
func TestReleaseIdentityOnlyUsesReviewedMembers(t *testing.T) {
	a := ReleaseRegistration{Name: "a", Key: "first", Available: true}
	b := ReleaseRegistration{Name: "b", Key: "second", Available: true}
	roster := []ReleaseRegistration{a, b}
	first, err := releaseIdentity("fleet", "", roster)
	require.NoError(t, err)
	require.Len(t, first, 32)
	again, err := releaseIdentity("fleet", "", []ReleaseRegistration{b, a})
	require.NoError(t, err)
	require.Equal(t, first, again)
	database, err := releaseIdentity("database", "a", roster)
	require.NoError(t, err)
	require.NotEqual(t, first, database)
	b.Available = false
	isolated, err := releaseIdentity("database", "a", []ReleaseRegistration{a, b})
	require.NoError(t, err)
	require.Equal(t, database, isolated)
	replacement := a
	replacement.Key = "new"
	changed, err := releaseIdentity("database", "a", []ReleaseRegistration{replacement, b})
	require.NoError(t, err)
	require.NotEqual(t, database, changed)
	for _, bad := range [][]ReleaseRegistration{nil, {a, a}, {a, b}, {{Name: "a", Available: true}},
		{{Key: "x", Available: true}}} {
		key, err := releaseIdentity("fleet", "", bad)
		require.ErrorIs(t, err, ErrUnavailable)
		require.Empty(t, key)
	}
}
