//go:build integration

package auth

import (
	"context"
	"sync"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

func coldLogin(t *testing.T) {
	t.Helper()
	restore := UseMinimumHashCostForTests()
	previous := cachedEqualizer.Swap(nil)
	t.Cleanup(func() {
		cachedEqualizer.Store(previous)
		restore()
	})
}

// Production-cost wall time is checked separately. Verify the cold path
// without depending on which test happened to populate the cache first.
func TestLoginColdStart(t *testing.T) {
	coldLogin(t)
	pool := setupTestPool(t)
	const email = "cold@fixture.invalid"
	id, err := CreateUser(t.Context(), pool, email, "fixture credential", RoleViewer)
	require.NoError(t, err)
	for _, c := range []struct {
		name, account, input string
		want                 error
	}{
		{"rejected", email, "wrong", ErrInvalidCredentials},
		{"empty", email, "", ErrInvalidCredentials},
		{"accepted", email, "fixture credential", nil},
		{"absent", "absent@fixture.invalid", "wrong", ErrInvalidCredentials},
		{"no account even on a matching dummy", "", "pg_sage timing equalizer", ErrInvalidCredentials},
	} {
		t.Run(c.name, func(t *testing.T) {
			cachedEqualizer.Store(nil)
			u, _, err := checkLogin(t.Context(), pool, c.account, c.input, "", nil)
			if c.want == nil {
				require.NoError(t, err)
				require.NotNil(t, u)
				require.Equal(t, id, u.ID)
			} else {
				require.ErrorIs(t, err, c.want)
				require.Nil(t, u)
			}
			cached := cachedEqualizer.Load()
			require.NotNil(t, cached)
			cost, err := bcrypt.Cost(cached.hash)
			require.NoError(t, err)
			require.Equal(t, bcrypt.MinCost, cost)
		})
	}
}

func TestLoginColdStartStopsBeforeComparison(t *testing.T) {
	coldLogin(t)
	pool := setupTestPool(t)
	deny := func(string) bool { return false }
	u, _, err := checkLogin(t.Context(), pool, "denied@fixture.invalid", "", "", deny)
	require.ErrorIs(t, err, ErrLoginLimited)
	require.Nil(t, u)
	require.Nil(t, cachedEqualizer.Load())

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	u, _, err = checkLogin(ctx, pool, "denied@fixture.invalid", "", "", nil)
	require.ErrorIs(t, err, ErrPasswordLookup)
	require.Nil(t, u)
	require.Nil(t, cachedEqualizer.Load())
}

func TestLoginColdStartSharesOneInitialization(t *testing.T) {
	coldLogin(t)
	var hashes [8][]byte
	var errs [8]error
	var group sync.WaitGroup
	start := make(chan struct{})
	for i := range hashes {
		group.Go(func() {
			<-start
			hashes[i], errs[i] = timingEqualizerHash()
		})
	}
	close(start)
	group.Wait()
	first := cachedEqualizer.Load()
	require.NotNil(t, first)
	for i, err := range errs {
		require.NoError(t, err)
		if string(hashes[i]) != string(first.hash) {
			t.Fatal("concurrent initialization built multiple comparison hashes")
		}
	}
}
