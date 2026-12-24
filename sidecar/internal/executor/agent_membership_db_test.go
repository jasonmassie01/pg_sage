package executor

import (
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// pg_auth_members has no row OID on PostgreSQL 14 and 15. Check the complete
// edges in a reproducible order, including an incoming edge for a group.
// The query reads an isolated fixture, with no shared mutable state.
func TestAgentPriorRoleMembership(t *testing.T) {
	f := newIdentityFixture(t)
	ctx := t.Context()
	for _, tc := range []struct {
		name  string
		edges int
	}{{f.actor, 3}, {f.owner, 1}, {f.app, 0}} {
		roles := []string{tc.name}
		var raw, ids []byte
		err := f.super.QueryRow(ctx, agentRolePrior, roles).Scan(&raw, &ids)
		require.NoError(t, err)
		require.NotContains(t, string(raw), "rolpassword")
		var prior []struct {
			Name       string
			Membership []json.RawMessage
		}
		require.NoError(t, json.Unmarshal(raw, &prior))
		require.Len(t, prior, 1)
		require.Equal(t, tc.name, prior[0].Name)
		require.Len(t, prior[0].Membership, tc.edges)
		checkMembershipOrder(t, f, prior[0].Membership, tc.name)
		checkAgentRoleIdentity(t, f, ids, roles)
	}
	var prior, ids []byte
	err := f.super.QueryRow(ctx, agentRolePrior, []string{"", " " + f.actor}).
		Scan(&prior, &ids)
	require.NoError(t, err)
	require.JSONEq(t, "[]", string(prior))
	require.JSONEq(t, "[]", string(ids))
}

func checkMembershipOrder(t *testing.T, f *identityFixture, got []json.RawMessage, name string) {
	t.Helper()
	rows, err := f.super.Query(t.Context(), `SELECT to_jsonb(m)
 FROM pg_catalog.pg_auth_members m JOIN pg_catalog.pg_roles r
   ON r.oid IN (m.member, m.roleid)
 WHERE r.rolname=$1 ORDER BY m.roleid, m.member, m.grantor`, name)
	require.NoError(t, err)
	defer rows.Close()
	var i int
	for rows.Next() {
		var edge []byte
		require.NoError(t, rows.Scan(&edge))
		require.Less(t, i, len(got))
		require.JSONEq(t, string(edge), string(got[i]))
		i++
	}
	require.NoError(t, rows.Err())
	require.Equal(t, len(got), i)
}

func checkAgentRoleIdentity(t *testing.T, f *identityFixture, ids []byte, roles []string) {
	t.Helper()
	ctx := t.Context()
	err := pgx.BeginFunc(ctx, f.super, func(tx pgx.Tx) error {
		a := AgentAttempt{identities: ids, op: AgentOperation{Roles: roles}}
		require.NoError(t, a.CheckRoles(ctx, tx))
		a.identities = []byte("[]")
		return a.CheckRoles(ctx, tx)
	})
	require.ErrorIs(t, err, errTargetChanged)
}
