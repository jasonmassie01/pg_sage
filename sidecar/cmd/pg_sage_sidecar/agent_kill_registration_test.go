package main

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/fleet"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

func TestAgentKillRosterIncludesUnreachable(t *testing.T) {
	mgr := fleet.NewManager(config.DefaultConfig())
	for _, name := range []string{"warehouse", "orders"} {
		mgr.RegisterInstance(&fleet.DatabaseInstance{Name: name,
			Status: &fleet.InstanceStatus{Connected: false, DatabaseName: name}})
	}
	rows, err := killTargets(mgr)(t.Context())
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.Equal(t, "orders", rows[0].Name)
	require.Equal(t, "warehouse", rows[1].Name)
	require.Nil(t, rows[0].Pool)
	require.Nil(t, rows[1].Pool)
}
