package grants

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pg-sage/sidecar/internal/agentguard"
	"github.com/pg-sage/sidecar/internal/agentguard/classify"
	"github.com/pg-sage/sidecar/internal/agentguard/decide"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/policy"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// A restored database can have grant history without a local role registration.
// Seed the historical ACL on a manual NOLOGIN role. Only revocation goes through
// the executor. This fixture never calls Ensure or asserts provisioning support.
func retainedACL(t *testing.T) (*fixture, *relation) {
	t.Helper()
	f, _ := unprovisionedGrantFixture(t)
	testdb.LockAgentRoles(t)
	f.schema = "retained"
	role := pgx.Identifier{f.p.BrokerRole()}.Sanitize()
	f.exec1(t, "CREATE ROLE "+role+" NOLOGIN")
	t.Cleanup(func() {
		for _, stmt := range []string{"DROP OWNED BY " + role, "DROP ROLE " + role} {
			if _, err := f.super.Exec(context.Background(), stmt); err != nil {
				t.Errorf("cleanup fixture role: %v", err)
			}
		}
	})
	f.exec1(t, "CREATE SCHEMA retained")
	f.exec1(t, "CREATE TABLE retained.orders (id integer, amount numeric, token text)")
	f.exec1(t, "GRANT USAGE ON SCHEMA retained TO "+role)
	f.exec1(t, "GRANT SELECT (id,amount) ON retained.orders TO "+role)
	classes := classify.NewStore(f.super)
	for name, class := range map[string]classify.Class{
		"id": classify.ClassClean, "amount": classify.ClassClean, "token": classify.ClassSecret,
	} {
		c, err := classes.ResolveColumn(t.Context(), f.schema, "orders", name)
		require.NoError(t, err)
		_, err = classes.Set(t.Context(), c, class, "review@example.invalid", "restored")
		require.NoError(t, err)
	}
	rel, err := resolveRelation(t.Context(), f.super, f.schema, "orders")
	require.NoError(t, err)
	require.Len(t, rel.columns, 3)
	require.True(t, f.can(t, f.p.BrokerRole(), "amount"))
	f.target.Executor = expiryExecutor(f)
	return f, rel
}

func expiryExecutor(f *fixture) *executor.Executor {
	ex := executor.New(f.super, config.DefaultConfig(), time.Now().Add(-40*24*time.Hour),
		func(string, string, ...any) {})
	ex.WithPolicyGate(policy.NewGate(policy.GateConfig{
		Runtime: func(context.Context, policy.ActionRequest) (policy.RuntimeState, error) {
			return policy.RuntimeState{EmergencyStop: true, TrustLevel: policy.TrustObservation}, nil
		},
		Policy: func(context.Context, policy.ActionRequest) (policy.Document, error) {
			return policy.UnattendedProfile(), nil
		},
	}))
	ex.WithPrincipalHold(func(ctx context.Context, pid string) (func(), error) {
		return decide.HoldActive(ctx, f.super, pid)
	})
	return ex
}

// No columns selects the schema USAGE row. Action 7401 is a fixture reference
// outside the local action log. Only new revoke actions are verified here.
func retainedRow(t *testing.T, f *fixture, rel *relation, cols ...string) Grant {
	t.Helper()
	kind, oid, name, priv := KindRelation, rel.oid, rel.qualified(), "SELECT"
	if len(cols) == 0 {
		kind, oid, name, priv, cols = KindSchema, rel.schemaOID, rel.schema, "USAGE", []string{}
	}
	g, err := scanGrant(f.super.QueryRow(t.Context(), insertGrantSQL, f.target.ID, f.p.ID,
		CapabilityRead, kind, int64(oid), name, int64(rel.schemaOID), cols, []string{priv},
		rel.me, time.Hour.Seconds(), int64(7401)))
	require.NoError(t, err)
	require.Positive(t, g.ID)
	require.Equal(t, StateActive, g.State)
	require.Equal(t, oid, g.ObjectOID)
	require.Equal(t, time.Hour, g.ExpiresAt.Sub(g.GrantedAt))
	return g
}

func TestRetainedLeaseExpiryPreservesOverlappingColumn(t *testing.T) {
	ctx := t.Context()
	f, rel := retainedACL(t)
	schema := retainedRow(t, f, rel)
	old := retainedRow(t, f, rel, "id", "amount")
	live := retainedRow(t, f, rel, "id")
	privs, err := RegistryPrivileges(ctx, f.super, f.p.ID)
	require.NoError(t, err)
	require.Len(t, privs, 3)
	require.Contains(t, privs, agentguard.Privilege{Kind: "column", OID: rel.oid, Attnum: 2,
		Name: "retained.orders.amount", Privilege: "SELECT"})
	f.expireNow(t, old.ID, schema.ID)
	checkRestoredColumns(t, f, old, live)

	rep, err := f.manager.ExpireDue(ctx, f.target, Fence{}, 2)
	require.NoError(t, err)
	require.Empty(t, rep.Failed)
	require.Equal(t, []int64{old.ID}, rep.Revoked)
	require.False(t, f.can(t, f.p.BrokerRole(), "amount"))
	require.True(t, f.can(t, f.p.BrokerRole(), "id"))
	require.True(t, f.schemaUsage(t, f.p.BrokerRole()))
	require.True(t, f.row(t, schema.ID).ExpiresAt.Equal(live.ExpiresAt))
	require.Equal(t, StateRevoked, f.row(t, old.ID).State)
	s := f.service(allow())
	user := *f.p.SponsorUserID
	out, err := s.RevokeNow(ctx, f.db, f.p.ID, live.ID, user)
	require.NoError(t, err)
	require.Positive(t, out.ActionID)
	require.NotNil(t, out.Schema)
	require.Equal(t, schema.ID, out.Schema.ID)
	require.Equal(t, &out.ActionID, out.Schema.RevokeActionID)
	require.Equal(t, &out.ActionID, f.row(t, live.ID).RevokeActionID)
	require.False(t, f.can(t, f.p.BrokerRole(), "id"))
	require.False(t, f.schemaUsage(t, f.p.BrokerRole()))
	require.Len(t, f.actions(t, executor.ActionTypeGuardRevoke), 2)
	checkRestoredHistory(t, f, old, live, schema)
}

func checkRestoredColumns(t *testing.T, f *fixture, old, live Grant) {
	t.Helper()
	ctx, c := t.Context(), f.checker()
	for _, g := range []Grant{old, live} {
		ok, err := c.LeaseActive(ctx, f.p.ID, itoa(g.ID), f.db)
		require.NoError(t, err)
		require.Equal(t, g.ID == live.ID, ok)
	}
	require.True(t, f.can(t, f.p.BrokerRole(), "amount"), "expired ACL still awaits reconciliation")
	check := func(cols ...string) error {
		return c.CheckObjects(ctx, f.p, f.db, f.target.Env, objects(f.schema, cols...))
	}
	require.NoError(t, check("id", ""))
	denied(t, check("id", "amount"), decide.ReasonLeaseExpired)
	denied(t, check("token"), decide.ReasonClassification)
	denied(t, check("absent"), decide.ReasonClassification)
	denied(t, c.CheckObjects(ctx, f.p, f.db, f.target.Env, []decide.Object{
		{Schema: f.schema, Relation: "missing", Column: "id"},
	}), decide.ReasonClassification)
}

func checkRestoredHistory(t *testing.T, f *fixture, old, live, schema Grant) {
	t.Helper()
	ctx, s := t.Context(), f.service(allow())
	filter := Filter{PrincipalID: f.p.ID, State: StateRevoked, Limit: 2}
	page, err := s.Grants(ctx, f.db, filter)
	require.NoError(t, err)
	require.Equal(t, []int64{live.ID, old.ID}, grantIDs(page.Items))
	require.Equal(t, itoa(old.ID), page.NextCursor)
	filter.Cursor = page.NextCursor
	tail, err := s.Grants(ctx, f.db, filter)
	require.NoError(t, err)
	require.Equal(t, []int64{schema.ID}, grantIDs(tail.Items))
	require.Empty(t, tail.NextCursor)
	_, err = s.RevokeNow(ctx, f.db, f.p.ID, old.ID, *f.p.SponsorUserID)
	require.ErrorIs(t, err, ErrNotActive)
	privs, err := RegistryPrivileges(ctx, f.super, f.p.ID)
	require.NoError(t, err)
	require.Empty(t, privs)
	var audited int
	err = f.super.QueryRow(ctx, `SELECT count(*) FROM sage.guard_grants g
 JOIN sage.action_log a ON a.id=g.revoke_action_id AND a.principal_id=g.principal_id
 JOIN sage.execution_attempt e ON e.action_id=a.id AND e.state='recorded'
 WHERE g.object_kind='relation' AND a.action_type='guard_revoke'
   AND ((g.id=$1 AND a.after_state->>'cause'='expired' AND a.approved_by IS NULL)
     OR (g.id=$2 AND a.after_state->>'cause'='operator' AND a.approved_by=$3))`,
		old.ID, live.ID, *f.p.SponsorUserID).Scan(&audited)
	require.NoError(t, err)
	require.Equal(t, 2, audited)
}

func TestRetainedLeaseRollbackAndRetry(t *testing.T) {
	f, rel := retainedACL(t)
	ctx := t.Context()
	g := retainedRow(t, f, rel, "id", "amount")
	f.expireNow(t, g.ID)
	f.exec1(t, `CREATE FUNCTION retained.refuse() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'reject grant settlement' USING ERRCODE='42501'; END $$`)
	f.exec1(t, `CREATE TRIGGER refuse BEFORE UPDATE ON sage.guard_grants
 FOR EACH ROW EXECUTE FUNCTION retained.refuse()`)
	rep, err := f.manager.ExpireDue(ctx, f.target, Fence{}, 1)
	require.NoError(t, err)
	require.Empty(t, rep.Revoked)
	require.Len(t, rep.Failed, 1)
	var cause *pgconn.PgError
	require.True(t, errors.As(rep.Failed[g.ID], &cause), "missing SQL error: %v", rep.Failed)
	require.Equal(t, "42501", cause.Code)
	require.True(t, f.can(t, f.p.BrokerRole(), "amount"))
	got := f.row(t, g.ID)
	require.Equal(t, StateActive, got.State)
	require.Nil(t, got.RevokeActionID)
	require.Nil(t, got.RevokedAt)
	f.exec1(t, "DROP TRIGGER refuse ON sage.guard_grants")
	rep, err = f.manager.ExpireDue(ctx, f.target, Fence{}, 1)
	require.NoError(t, err)
	require.Empty(t, rep.Failed)
	require.Equal(t, []int64{g.ID}, rep.Revoked)
	require.False(t, f.can(t, f.p.BrokerRole(), "amount"))
	var outcomes []string
	err = f.super.QueryRow(ctx, `SELECT array_agg(outcome::text ORDER BY id) FROM sage.action_log
 WHERE action_type='guard_revoke' AND principal_id=$1`, f.p.ID).Scan(&outcomes)
	require.NoError(t, err)
	require.Equal(t, []string{"failed", "success"}, outcomes)
}

// The foreign grantor has already cleaned up. A retained incomplete receipt
// must still block the lease until a current leader verifies the live ACL.
func TestRetainedLeaseRequiresCurrentLeaderToClearResidue(t *testing.T) {
	ctx := t.Context()
	f, rel := retainedACL(t)
	closed := retainedRow(t, f, rel, "id")
	live := retainedRow(t, f, rel, "id", "amount")
	_, err := f.super.Exec(ctx, `UPDATE sage.guard_grants
 SET revoked_at=now(),state='revoke_incomplete',revoke_detail='foreign privilege'
 WHERE id=$1`, closed.ID)
	require.NoError(t, err)
	f.exec1(t, `INSERT INTO sage.fleet_leader_lease(scope,holder,epoch,expires_at)
 VALUES ('expiry','worker',2,now()+interval '1 hour')`)
	c := f.checker()
	ok, err := c.LeaseActive(ctx, f.p.ID, itoa(live.ID), f.db)
	require.NoError(t, err)
	require.False(t, ok)
	denied(t, c.CheckObjects(ctx, f.p, f.db, f.target.Env, objects(f.schema, "id")),
		decide.ReasonLeaseExpired)
	fence := Fence{Control: f.super, Scope: "expiry", Holder: "worker", Epoch: 1}
	rep, err := f.manager.ExpireDue(ctx, f.target, fence, 1)
	require.ErrorIs(t, err, ErrFenced)
	require.Empty(t, rep.Completed)
	require.Equal(t, StateRevokeIncomplete, f.row(t, closed.ID).State)
	fence.Epoch = 2
	rep, err = f.manager.ExpireDue(ctx, f.target, fence, 1)
	require.NoError(t, err)
	require.Equal(t, []int64{closed.ID}, rep.Completed)
	require.Empty(t, rep.Failed)
	got := f.row(t, closed.ID)
	require.Equal(t, StateRevoked, got.State)
	require.Equal(t, "foreign privilege; residue cleared", got.RevokeDetail)
	ok, err = c.LeaseActive(ctx, f.p.ID, itoa(live.ID), f.db)
	require.NoError(t, err)
	require.True(t, ok)
	rep, err = f.manager.ExpireDue(ctx, f.target, fence, MaxPass)
	require.NoError(t, err)
	require.Empty(t, rep.Completed)
	require.Empty(t, f.actions(t, executor.ActionTypeGuardRevoke))
}

func TestRetainedLeaseCannotFollowRecreatedRelation(t *testing.T) {
	f, rel := retainedACL(t)
	ctx := t.Context()
	old := retainedRow(t, f, rel, "id", "amount")
	f.exec1(t, "DROP TABLE retained.orders")
	f.exec1(t, "CREATE TABLE retained.orders(id integer, amount numeric)")
	newRel, err := resolveRelation(ctx, f.super, f.schema, "orders")
	require.NoError(t, err)
	require.NotEqual(t, old.ObjectOID, newRel.oid)
	// No named column means classification alone cannot block the old lease.
	err = f.checker().CheckObjects(ctx, f.p, f.db, f.target.Env, objects(f.schema, ""))
	denied(t, err, decide.ReasonClassification)
	f.expireNow(t, old.ID)
	rep, err := f.manager.ExpireDue(ctx, f.target, Fence{}, 1)
	require.NoError(t, err)
	require.Empty(t, rep.Failed)
	require.Equal(t, []int64{old.ID}, rep.Revoked)
	got := f.row(t, old.ID)
	require.Equal(t, "the object was dropped", got.RevokeDetail)
	require.Equal(t, StateRevoked, got.State)
	require.Equal(t, []string{""}, f.actions(t, executor.ActionTypeGuardRevoke))
	require.False(t, f.can(t, f.p.BrokerRole(), "id"))
}

// Exercise the catalog check independently of role admission. A manual role
// and a clean classification alone can never establish authority to grant.
func TestRetainedLeasePreflightRequiresCurrentGrantOptions(t *testing.T) {
	f, rel := retainedACL(t)
	ctx := t.Context()
	request := f.request("id")
	out, err := f.manager.Grant(ctx, request)
	denied(t, err, ReasonNoRoles)
	require.Equal(t, GrantResult{}, out)
	f.exec1(t, "GRANT CREATE ON SCHEMA retained TO PUBLIC")
	_, err = f.manager.planRelations(ctx, request)
	d := denied(t, err, agentguard.ReasonPublicCreate)
	require.Equal(t, `REVOKE CREATE ON SCHEMA "retained" FROM PUBLIC;`, d.Fix)
	f.exec1(t, "REVOKE CREATE ON SCHEMA retained FROM PUBLIC")
	_, err = f.manager.planRelations(ctx, f.request("id", "token"))
	d = denied(t, err, decide.ReasonClassification)
	require.Contains(t, d.Detail, "secret")
	_, err = f.manager.planRelations(ctx, f.request("id", "missing"))
	require.ErrorIs(t, err, agentguard.ErrNotFound)
	// The fixture owner has no explicit SELECT WITH GRANT OPTION ACL.
	_, err = f.manager.planRelations(ctx, request)
	d = denied(t, err, agentguard.ReasonGrantorLacksPrivilege)
	require.Equal(t, `GRANT SELECT ("id") ON TABLE "retained"."orders" TO `+
		ident(rel.me)+" WITH GRANT OPTION;", d.Fix)
	_, err = f.manager.planRelations(ctx, f.request())
	d = denied(t, err, decide.ReasonClassification)
	require.Contains(t, d.Detail, "no column")
	require.Empty(t, f.actions(t, executor.ActionTypeGuardGrant))
	require.False(t, f.can(t, f.p.BrokerRole(), "token"))
}
