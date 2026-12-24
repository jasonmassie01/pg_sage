package upkeep

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/agentguard"
	"github.com/pg-sage/sidecar/internal/schema"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// Give each pass its own baseline and finding set. No role-management contract
// is required for reading the catalog or reporting missing registrations.
func posturePool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := testdb.CreateDatabase(t, "upkeep_posture")
	pool := testdb.PinnedPool(t, dsn)
	require.NoError(t, schema.Bootstrap(t.Context(), pool))
	return pool
}

func TestDriftMissingPairIsFencedDeduplicatedAndResolved(t *testing.T) {
	pool := posturePool(t)
	p := newPrincipal(t, pool, createUser(t, pool, "admin"))
	key := uniqKey()
	registerRoles(t, pool, p, key, agentguard.RoleStatusActive, time.Hour)
	db := target(pool, key)
	db.Executor = nil
	unknown := agentguard.KillTarget{Name: "unknown", Pool: pool}
	r := runner(t, pool, &fakeRoles{}, weekly(), db, unknown)
	lease := takeLease(t, pool, uniq("drift"))
	stale := lease
	stale.Epoch--
	ctx := t.Context()
	rep, err := r.ReconcileDrift(ctx, stale)
	require.ErrorIs(t, err, ErrFenced)
	require.Zero(t, rep.Roles)
	require.Equal(t, 0, findingCount(t, pool, DriftFindingCategory, p.LoginRole(), "open"))

	reports := concurrentDrift(t, r, lease)
	for _, got := range reports {
		require.Equal(t, 1, got.Clusters)
		require.Equal(t, 2, got.Roles)
		require.Len(t, got.Drift, 2)
		require.Len(t, got.Failed, 1)
		require.Contains(t, got.Failed["unknown"], "cluster identity")
		for _, role := range []string{p.LoginRole(), p.BrokerRole()} {
			d, ok := driftOf(got, role)
			require.True(t, ok)
			require.Equal(t, RoleDrift{PrincipalID: p.ID, Role: role, ClusterKey: key,
				Database: db.Name, Narrowing: []string{"role " + role +
					" is registered but missing from the cluster"}}, d)
			require.Equal(t, 1, findingCount(t, pool, DriftFindingCategory, role, "open"))
			sev, title, sql, open := findingOf(t, pool, DriftFindingCategory, role)
			require.True(t, open)
			require.Equal(t, "warning", sev)
			require.Contains(t, title, role)
			require.Empty(t, sql)
		}
	}
	require.NoError(t, agentguard.NewStore(pool).SetClusterRoleStatus(ctx, p.ID, key,
		agentguard.RoleStatusRetired, nil))
	rep, err = r.ReconcileDrift(ctx, lease)
	require.NoError(t, err)
	require.Zero(t, rep.Roles)
	require.Empty(t, rep.Drift)
	for _, role := range []string{p.LoginRole(), p.BrokerRole()} {
		require.Equal(t, 1, findingCount(t, pool, DriftFindingCategory, role, "resolved"))
	}
}

func concurrentDrift(t *testing.T, r *Runner, f Fence) [2]DriftReport {
	t.Helper()
	var reports [2]DriftReport
	var errs [2]error
	var wg sync.WaitGroup
	ctx := t.Context()
	for i := range reports {
		wg.Go(func() { reports[i], errs[i] = r.ReconcileDrift(ctx, f) })
	}
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	return reports
}

// NOLOGIN, no password, one grant on an empty table in our disposable database.
// A name collision aborts the transaction before cleanup can be registered.
// PostgreSQL quotes the role identifier. Cleanup also requires its original OID.
func postureRole(t *testing.T, pool *pgxpool.Pool, role string) {
	t.Helper()
	testdb.LockAgentRoles(t)
	ctx := t.Context()
	var oid uint32
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var create, grant string
		if err := tx.QueryRow(ctx, `SELECT format('CREATE ROLE %I NOLOGIN', $1::text),
			format('GRANT SELECT ON public.upkeep_probe TO %I', $1::text)`, role).
			Scan(&create, &grant); err != nil {
			return err
		}
		for _, sql := range []string{create, "CREATE TABLE public.upkeep_probe(id int)", grant} {
			if _, err := tx.Exec(ctx, sql); err != nil {
				return err
			}
		}
		return tx.QueryRow(ctx, "SELECT oid FROM pg_roles WHERE rolname=$1", role).Scan(&oid)
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx := context.Background()
		var drop string
		err := pool.QueryRow(ctx, `SELECT format('DROP ROLE %I', rolname)
			FROM pg_roles WHERE rolname=$1 AND oid=$2 AND NOT rolcanlogin`, role, oid).
			Scan(&drop)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, "DROP TABLE public.upkeep_probe")
		require.NoError(t, err)
		_, err = pool.Exec(ctx, drop)
		require.NoError(t, err)
		_, err = agentguard.ReadRoleState(ctx, pool, role)
		require.ErrorIs(t, err, agentguard.ErrNotFound)
	})
}

func TestDriftRefusedCorrectionsKeepTheEvidenceAndGrant(t *testing.T) {
	pool := posturePool(t)
	ctx := t.Context()
	p := newPrincipal(t, pool, createUser(t, pool, "admin"))
	key := uniqKey()
	registerRoles(t, pool, p, key, agentguard.RoleStatusActive, time.Hour)
	role := p.BrokerRole()
	postureRole(t, pool, role)
	db := target(pool, key)
	db.Executor = nil
	r := runner(t, pool, &fakeRoles{}, weekly(), db)
	rep, err := r.ReconcileDrift(ctx, Fence{})
	require.NoError(t, err)
	require.Contains(t, rep.Failed[db.Name+"/"+role], "no PUBLIC baseline")
	d, ok := driftOf(rep, role)
	require.True(t, ok)
	require.Contains(t, d.Fix, "no executor on "+db.Name)
	require.Empty(t, d.ActionIDs)

	n, err := agentguard.RecordPublicBaseline(ctx, pool)
	require.NoError(t, err)
	require.Positive(t, n)
	_, err = pool.Exec(ctx, `INSERT INTO sage.guard_grants
		(database_id, principal_id, lane, capability, object_oid, object_name, columns,
		 privileges, grantor, expires_at, grant_action_id)
		VALUES(gen_random_uuid(), $1, 'broker', 'edit', 'public.upkeep_probe'::regclass,
		 'public.upkeep_probe', '{id}', '{UPDATE}', current_user, now()+interval '1 hour', 1)`,
		p.ID)
	require.NoError(t, err)
	x := &refusalExecutor{}
	db.Executor = x
	rep, err = runner(t, pool, &fakeRoles{}, weekly(), db).ReconcileDrift(ctx, Fence{})
	require.NoError(t, err)
	require.Empty(t, rep.Failed)
	require.Len(t, x.requests, 2)
	for _, req := range x.requests {
		require.Equal(t, []string{"role:" + role}, req.TargetObjs)
	}
	d, ok = driftOf(rep, role)
	require.True(t, ok)
	require.Contains(t, d.Narrowing, "granted UPDATE on column public.upkeep_probe.id is missing")
	require.Contains(t, d.Widening, "has SELECT on relation public.upkeep_probe, not granted by "+
		"governance")
	require.Contains(t, d.Fix, "correction refused")
	require.Contains(t, d.Fix, "ALTER ROLE "+role+" WITH CONNECTION LIMIT 2")
	require.Contains(t, d.Fix, "REVOKE SELECT ON TABLE")
	require.Empty(t, d.Corrected)
	require.Empty(t, d.ActionIDs)
	assertGrantUnchanged(t, pool, d)
}

func assertGrantUnchanged(t *testing.T, pool *pgxpool.Pool, d RoleDrift) {
	t.Helper()
	sev, _, sql, open := findingOf(t, pool, DriftFindingCategory, d.Role)
	require.True(t, open)
	require.Equal(t, "critical", sev)
	require.Equal(t, d.Fix, sql)
	st, err := agentguard.ReadRoleState(t.Context(), pool, d.Role)
	require.NoError(t, err)
	require.False(t, st.CanLogin)
	require.Equal(t, -1, st.ConnLimit)
	var held, missing, logged bool
	err = pool.QueryRow(t.Context(), `SELECT
		has_table_privilege($1, 'public.upkeep_probe', 'SELECT'),
		has_column_privilege($1, 'public.upkeep_probe', 'id', 'UPDATE'),
		EXISTS(SELECT FROM sage.action_log WHERE principal_id=$2)`, d.Role, d.PrincipalID).
		Scan(&held, &missing, &logged)
	require.NoError(t, err)
	require.True(t, held)
	require.False(t, missing)
	require.False(t, logged)
}
