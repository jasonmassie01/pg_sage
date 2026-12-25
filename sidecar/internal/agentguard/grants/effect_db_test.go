package grants

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

func TestGuardEffectGrantAndRevoke(t *testing.T) {
	f := newFixture(t)
	g := f.grantID(t)
	result, err := f.manager.Revoke(t.Context(), RevokeRequest{Target: f.target,
		GrantID: g.ID, Cause: CauseOperator, ApprovedBy: 1})
	require.NoError(t, err)
	require.False(t, f.can(t, f.p.BrokerRole(), "id"))
	var n int
	err = f.super.QueryRow(t.Context(), `SELECT count(*) FROM sage.execution_attempt a
    JOIN sage.action_log l ON a.action_id=l.id WHERE l.id IN ($1,$2)
    AND a.effect_kind=l.action_type AND a.state='recorded'
    AND a.pre_state->>'principal_id'=$3 AND a.pre_state->'objects' @>
    jsonb_build_array(jsonb_build_object('oid',$4::bigint))`,
		g.GrantActionID, result.ActionID, f.p.ID, g.ObjectOID).Scan(&n)
	require.NoError(t, err)
	require.Equal(t, 2, n)
}

func TestGuardEffectSettlementRollsBackGrant(t *testing.T) {
	f := newFixture(t)
	_, err := f.super.Exec(t.Context(), "REVOKE UPDATE ON sage.execution_attempt FROM "+
		pgx.Identifier{f.adminRol}.Sanitize())
	require.NoError(t, err)
	out, err := f.manager.Grant(t.Context(), f.request("id"))
	require.Error(t, err)
	require.Zero(t, out.ActionID)
	require.False(t, f.can(t, f.p.BrokerRole(), "id"))
	require.False(t, f.schemaUsage(t, f.p.BrokerRole()))
}
