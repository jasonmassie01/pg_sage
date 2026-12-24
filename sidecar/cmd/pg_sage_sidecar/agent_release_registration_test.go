package main

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/agentguard"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

func TestAgentReleaseRosterGuardsPublicationAndKeepsHealthSeparate(t *testing.T) {
	mgr := fleet.NewManager(config.DefaultConfig())
	pool, err := pgxpool.New(t.Context(), testdb.SkipUnlessLive(t))
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	inst := &fleet.DatabaseInstance{Name: "orders", Pool: pool,
		Status: &fleet.InstanceStatus{Connected: true, DatabaseName: "orders"}}
	mgr.RegisterInstance(inst)
	snapshot := func() agentguard.ReleaseRegistration {
		var got agentguard.ReleaseRegistration
		err := releaseRoster(mgr)(t.Context(), func(rows []agentguard.ReleaseRegistration) error {
			require.Len(t, rows, 1)
			got = rows[0]
			return nil
		})
		require.NoError(t, err)
		return got
	}
	before := pool.Stat().AcquireCount()
	first := snapshot()
	require.True(t, first.Available)
	require.NotEqual(t, "", first.Key)
	require.Equal(t, inst.RegistrationKey(), first.Key)
	inst.UpdateStatus(func(s *fleet.InstanceStatus) { s.Connected = false })
	offline := snapshot()
	require.False(t, offline.Available)
	require.Equal(t, first.Key, offline.Key)
	inst.UpdateStatus(func(s *fleet.InstanceStatus) { s.Connected = true })
	require.Equal(t, first, snapshot())
	verifyPinnedRelease(t, mgr)
	require.Equal(t, before, pool.Stat().AcquireCount())
	// Even a publication reusing the exact same instance pointer has a new key.
	mgr.RegisterInstance(inst)
	latest := snapshot()
	require.NotEqual(t, first.Key, latest.Key)
	require.Equal(t, inst.RegistrationKey(), latest.Key)
}

func verifyPinnedRelease(t *testing.T, mgr *fleet.DatabaseManager) {
	t.Helper()
	err := releaseRoster(mgr)(t.Context(), func(_ []agentguard.ReleaseRegistration) error {
		ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
		defer cancel()
		attempted := make(chan error, 1)
		go func() {
			attempted <- mgr.WithLifecycle(ctx, func(*fleet.LifecycleMutation) error { return nil })
		}()
		require.ErrorIs(t, <-attempted, context.DeadlineExceeded)
		return nil
	})
	require.NoError(t, err)
}

func TestAgentReleaseRosterNeedsManager(t *testing.T) {
	err := releaseRoster(nil)(t.Context(), func(_ []agentguard.ReleaseRegistration) error {
		t.Fatal("no manager to reserve")
		return nil
	})
	require.ErrorIs(t, err, agentguard.ErrUnavailable)
}
