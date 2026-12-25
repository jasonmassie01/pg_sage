package agentguard

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

func TestKill_UnreachableRegistrationDoesNotEraseReachableWork(t *testing.T) {
	f := newKillFixture(t)
	p, _ := f.ensured(t)
	f.targets = append(f.targets, KillTarget{Name: "offline"})
	report, err := f.sw.Kill(t.Context(), killPrincipal(p))
	require.NoError(t, err)
	require.False(t, report.Verified)
	require.Len(t, report.Databases, 2)
	byName := map[string]DatabaseReport{}
	for _, row := range report.Databases {
		byName[row.Name] = row
	}
	require.True(t, byName[f.db].Verified)
	require.Positive(t, byName[f.db].ActionID)
	require.Equal(t, 2, byName[f.db].RolesDisabled)
	require.False(t, byName["offline"].Verified)
	require.Contains(t, byName["offline"].Error, "unavailable")
	require.Zero(t, byName["offline"].ActionID)
	requireManualRolesDisabled(t, f, p)
	require.Equal(t, StatusFrozen, mustGet(t, f.store, p.ID).Status)
	var saved bool
	err = f.super.QueryRow(t.Context(), `SELECT report->>'verified'='false'
 AND jsonb_array_length(report->'databases')=2 FROM sage.guard_kills WHERE id=$1`,
		report.KillID).Scan(&saved)
	require.NoError(t, err)
	require.True(t, saved)
}

func TestKill_UnreachableDatabaseStillFreezesOnlyItsOwnRequests(t *testing.T) {
	f := newKillFixture(t)
	p, _ := f.ensured(t)
	f.targets = append(f.targets, KillTarget{Name: "offline"})
	report, err := f.sw.Kill(t.Context(), KillRequest{Scope: KillScopeDatabase, ID: "offline",
		Actor: "admin@example.invalid", Reason: "unavailable member"})
	require.NoError(t, err)
	require.False(t, report.Verified)
	require.Len(t, report.Databases, 1)
	require.Equal(t, "offline", report.Databases[0].Name)
	require.Contains(t, report.Databases[0].Error, "unavailable")
	frozen, _, err := f.sw.Frozen(t.Context(), p.ID, "offline")
	require.NoError(t, err)
	require.True(t, frozen)
	other, _, err := f.sw.Frozen(t.Context(), p.ID, f.db)
	require.NoError(t, err)
	require.False(t, other)
	live, limit := f.attrs(t, p.BrokerRole())
	require.True(t, live)
	require.Equal(t, 2, limit)
}
