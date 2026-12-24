package upkeep

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

func TestGuardEffectDriftCorrectionHasReceipt(t *testing.T) {
	c, p := driftCluster(t)
	table := c.ownTable(t)
	ctx := t.Context()
	_, err := c.admin.Exec(ctx, "GRANT SELECT ON "+table+" TO "+p.BrokerRole())
	require.NoError(t, err)
	rep, err := c.driftRunner(t).ReconcileDrift(ctx, Fence{})
	require.NoError(t, err)
	d, ok := driftOf(rep, p.BrokerRole())
	require.True(t, ok)
	require.Len(t, d.ActionIDs, 1)
	var state string
	err = c.super.QueryRow(ctx, `SELECT state FROM sage.execution_attempt
    WHERE action_id=$1 AND effect_kind='guard_revoke'
       AND pre_state->>'principal_id'=$2 AND operation LIKE '%REVOKE%'`,
		d.ActionIDs[0], p.ID).Scan(&state)
	require.NoError(t, err)
	require.Equal(t, "recorded", state)
	require.False(t, c.can(t, p.BrokerRole(), table, "SELECT"))
}

// A drift correction that crashed before committing leaves an open
// guard_revoke:<principal> attempt; it must not refuse every later
// correction of the principal as indeterminate.
func TestGuardEffectStaleRevokeAttemptDoesNotBlockDriftCorrection(t *testing.T) {
	c, p := driftCluster(t)
	table := c.ownTable(t)
	ctx := t.Context()
	var stale int64
	err := c.super.QueryRow(ctx, `INSERT INTO sage.execution_attempt
		(database_name, effect_kind, content_hash, idempotency_key, operation, inverse,
		 pre_state, started_at)
		VALUES (current_database(), 'guard_revoke', 'stale', 'guard_revoke:' || $1,
		 'guard_revoke {}', '', '{}', clock_timestamp() - interval '10 minutes')
		RETURNING id`, p.ID).Scan(&stale)
	require.NoError(t, err)
	_, err = c.admin.Exec(ctx, "GRANT SELECT ON "+table+" TO "+p.BrokerRole())
	require.NoError(t, err)
	rep, err := c.driftRunner(t).ReconcileDrift(ctx, Fence{})
	require.NoError(t, err)
	d, ok := driftOf(rep, p.BrokerRole())
	require.True(t, ok)
	require.Len(t, d.ActionIDs, 1)
	require.False(t, c.can(t, p.BrokerRole(), table, "SELECT"))
	var state string
	err = c.super.QueryRow(ctx, `SELECT state FROM sage.execution_attempt WHERE id = $1`,
		stale).Scan(&state)
	require.NoError(t, err)
	require.Equal(t, "failed", state)
}
