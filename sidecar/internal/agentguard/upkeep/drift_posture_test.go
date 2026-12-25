package upkeep

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/agentguard"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// These pure comparisons share no state. The live tests exercise concurrent passes.
func TestDriftManualFixesStaySeparateFromAutomaticCorrections(t *testing.T) {
	st := agentguard.RoleState{
		Name: `Ops"Role`, CanLogin: true, ConnLimit: -1,
		Superuser: true, CreateRole: true, CreateDB: true, BypassRLS: true,
		Replication: true, Owned: 2, Dangerous: []string{"pg_write_all_data"},
		MemberOf: []string{"pg_write_all_data", `9"team`},
	}
	d, automatic := attributeDrift(st, expected{})
	require.Empty(t, d.Narrowing)
	require.Len(t, d.Widening, 10)
	require.Contains(t, d.Widening, "owns 2 objects")
	require.Contains(t, d.Widening, "is a member of pg_write_all_data")
	require.Contains(t, d.Widening, `is a member of 9"team`)
	require.Equal(t, []string{`ALTER ROLE "Ops""Role" WITH NOLOGIN CONNECTION LIMIT 0`},
		automatic)
	require.Equal(t, `ALTER ROLE "Ops""Role" WITH NOSUPERUSER NOBYPASSRLS NOREPLICATION `+
		`NOCREATEROLE NOCREATEDB;
REVOKE pg_write_all_data FROM "Ops""Role"; -- or the role granting it
REASSIGN OWNED BY "Ops""Role" TO <the owning role>; -- in each database, then DROP OWNED BY `+
		`"Ops""Role";
REVOKE "9""team" FROM "Ops""Role";`, d.Fix)
}

func TestDriftLaneLimitsNeverRestoreMissingAccess(t *testing.T) {
	cr := agentguard.ClusterRole{BrokerRole: "broker", LoginRole: "direct",
		Status: agentguard.RoleStatusActive}
	cfg := agentguard.DefaultRoleConfig()
	require.Equal(t, expected{limit: 5}, expectedAttrs(cr, cr.LoginRole, cfg))
	want := expectedAttrs(cr, cr.BrokerRole, cfg)
	require.Equal(t, expected{login: true, limit: 2}, want)
	st := agentguard.RoleState{Name: cr.BrokerRole, CanLogin: true, ConnLimit: 2}
	d, edits := attributeDrift(st, want)
	require.True(t, d.empty())
	require.Empty(t, edits)

	st.CanLogin, st.ConnLimit = false, 1
	d, edits = attributeDrift(st, want)
	require.Equal(t, []string{"cannot log in although governance has it active",
		"connection limit 1 is below the recorded 2"}, d.Narrowing)
	require.Empty(t, d.Widening)
	require.Empty(t, d.Fix)
	require.Empty(t, edits)
	cr.Status = agentguard.RoleStatusKilled
	for _, role := range []string{cr.BrokerRole, cr.LoginRole} {
		require.Equal(t, expected{}, expectedAttrs(cr, role, cfg))
		d, edits = attributeDrift(agentguard.RoleState{Name: role}, expected{})
		require.True(t, d.empty())
		require.Empty(t, edits)
	}
}

func TestDriftDiscoveryFailureIsDistinguishableFromEmptyFleet(t *testing.T) {
	fault := errors.New("fleet discovery interrupted")
	targets := func(context.Context) ([]agentguard.KillTarget, error) { return nil, fault }
	r, err := New(&pgxpool.Pool{}, &fakeRoles{}, targets, weekly())
	require.NoError(t, err)
	rep, err := r.ReconcileDrift(t.Context(), Fence{})
	require.ErrorIs(t, err, fault)
	require.ErrorContains(t, err, "listing databases for drift")
	require.Empty(t, rep.Drift)
	require.Zero(t, rep.Clusters)

	r = runner(t, &pgxpool.Pool{}, &fakeRoles{}, weekly(), agentguard.KillTarget{})
	rep, err = r.ReconcileDrift(t.Context(), Fence{})
	require.NoError(t, err)
	require.Zero(t, rep.Clusters)
	require.Empty(t, rep.Failed)
	require.Empty(t, rep.Drift)
}
