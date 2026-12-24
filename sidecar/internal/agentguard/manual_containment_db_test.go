package agentguard

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// A DBA may have enabled login on an unmanaged role. Generate a test-only
// SCRAM credential on the existing fixture pair. Never register it with Guard.
func manualBrokerSession(t *testing.T, f *killFixture, p Principal) {
	t.Helper()
	ctx, role := t.Context(), p.BrokerRole()
	pwd, err := newBrokerSecret()
	require.NoError(t, err)
	verifier, err := newScramVerifier(pwd)
	require.NoError(t, err)
	_, err = f.super.Exec(ctx, "ALTER ROLE "+ident(role)+" PASSWORD "+literal(verifier))
	require.NoError(t, err)
	_, err = f.super.Exec(ctx, "GRANT CONNECT ON DATABASE "+ident(f.db)+" TO "+ident(role))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := f.super.Exec(context.Background(),
			"REVOKE CONNECT ON DATABASE "+ident(f.db)+" FROM "+ident(role))
		require.NoError(t, err)
	})
	conn, err := pgx.Connect(ctx, withUser(t, f.dsn, role, pwd))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close(context.Background())) })
	var user, database string
	err = conn.QueryRow(ctx, "SELECT current_user, current_database()").Scan(&user, &database)
	require.NoError(t, err)
	require.Equal(t, role, user)
	require.Equal(t, f.db, database)
	f.waitBackend(t, f.super, role, 1)
	findings, err := CheckBackends(ctx, f.admin, f.store, f.cluster.Key)
	require.NoError(t, err)
	for _, finding := range findings {
		if finding.Role == role {
			require.Equal(t, 1, finding.Sessions)
			require.Contains(t, finding.Problems, "is not a registered agent role")
			return
		}
	}
	t.Fatal("the active unmanaged session had no registration finding")
}

// This package's own fixture database is the only target. A database kill
// must preserve the principal's permissions elsewhere in the cluster.
func TestManualRoleDatabaseKillLeavesClusterLoginAlone(t *testing.T) {
	f, p := manualGuard(t)
	ctx := t.Context()
	token := f.agentToken(t, p).ID
	queued := f.pendingApproval(t, p, "pending")
	manualBrokerSession(t, f, p)
	req := KillRequest{Scope: KillScopeDatabase, ID: uniqName("absent"),
		Actor: "operator", Reason: "isolate fixture"}
	bad, err := f.sw.Kill(ctx, req)
	require.ErrorIs(t, err, ErrNotFound)
	require.Zero(t, bad.KillID)
	require.Equal(t, "pending", f.queueStatus(t, queued))
	require.Equal(t, 1, countBackends(t, f.super, p.BrokerRole()))
	req.ID = f.db
	t.Cleanup(func() {
		_, err := f.super.Exec(context.Background(), `UPDATE sage.guard_freezes
			SET cleared_at = now(), cleared_by = 'fixture cleanup'
			WHERE scope = 'database' AND target = $1 AND cleared_at IS NULL`, f.db)
		require.NoError(t, err)
	})
	rep, err := f.sw.Kill(ctx, req)
	require.NoError(t, err)
	require.True(t, rep.Verified)
	require.Positive(t, rep.KillID)
	require.Empty(t, rep.ControlError)
	require.Len(t, rep.Databases, 1)
	require.Equal(t, 1, rep.Databases[0].BackendsTerminated)
	require.Zero(t, rep.Databases[0].RolesDisabled)
	require.Zero(t, countBackends(t, f.super, p.BrokerRole()))
	require.Equal(t, "cancelled_kill", f.queueStatus(t, queued))
	require.False(t, f.tokenRevoked(t, token))
	require.Equal(t, StatusActive, mustGet(t, f.store, p.ID).Status)
	login, limit := f.attrs(t, p.BrokerRole())
	require.True(t, login)
	require.Equal(t, 4, limit)
	checkManualDatabaseRelease(t, f, p)
	requireUnmanaged(t, f, p)
}

func checkManualDatabaseRelease(t *testing.T, f *killFixture, p Principal) {
	t.Helper()
	ctx := t.Context()
	one, two := f.newAdmin(t), f.newAdmin(t)
	req := ReleaseRequest{Scope: KillScopeDatabase, Database: f.db, Reason: "closed",
		Actor: one.email, ActorUserID: one.id}
	first, err := f.sw.reviewedRelease(ctx, req)
	require.NoError(t, err)
	require.True(t, first.Pending && !first.Applied)
	require.Equal(t, 2, first.Quorum)
	require.Positive(t, first.RequestID)
	again, err := f.sw.reviewedRelease(ctx, req)
	require.NoError(t, err)
	require.Equal(t, first, again)
	frozen, why, err := f.sw.Frozen(ctx, p.ID, f.db)
	require.NoError(t, err)
	require.True(t, frozen)
	require.Contains(t, why, "isolate fixture")
	frozen, why, err = f.sw.Frozen(ctx, p.ID, uniqName("other"))
	require.NoError(t, err)
	require.False(t, frozen)
	require.Empty(t, why)
	req.Actor, req.ActorUserID = two.email, two.id
	second, err := f.sw.reviewedRelease(ctx, req)
	require.NoError(t, err)
	require.True(t, second.Applied && !second.Pending)
	require.Equal(t, first.RequestID, second.RequestID)
	frozen, why, err = f.sw.Frozen(ctx, p.ID, f.db)
	require.NoError(t, err)
	require.False(t, frozen)
	require.Empty(t, why)
	replay, err := f.sw.reviewedRelease(ctx, req)
	require.ErrorIs(t, err, ErrNotFrozen)
	require.False(t, replay.Pending || replay.Applied)
}

// Hold a real catalog row until both the disable and verification retries
// have finished. The other role and the token must still be contained.
func TestManualRoleBlockedCatalogDoesNotVerify(t *testing.T) {
	f, p := manualGuard(t)
	ctx := t.Context()
	token := f.agentToken(t, p).ID
	f.cfg.LockTimeout = 100 * time.Millisecond
	f.cfg.Attempts = 2
	f.rebuild(t)
	tx, err := f.super.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() {
		if err := tx.Rollback(context.Background()); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Errorf("release broker catalog lock: %v", err)
		}
	})
	_, err = tx.Exec(ctx, "ALTER ROLE "+ident(p.BrokerRole())+" CONNECTION LIMIT 3")
	require.NoError(t, err)
	rep, err := f.sw.Kill(ctx, killPrincipal(p))
	require.NoError(t, err)
	require.False(t, rep.Verified)
	require.Empty(t, rep.ControlError)
	require.Len(t, rep.Databases, 1)
	db := rep.Databases[0]
	require.False(t, db.Verified || db.Direct)
	require.Equal(t, 1, db.RolesDisabled)
	require.Contains(t, db.Error, "could not disable 1 agent role")
	require.Contains(t, db.Error, p.BrokerRole())
	require.True(t, f.tokenRevoked(t, token))
	var outcome string
	err = f.super.QueryRow(ctx, "SELECT outcome FROM sage.action_log WHERE id = $1",
		db.ActionID).Scan(&outcome)
	require.NoError(t, err)
	require.Equal(t, "failed", outcome)
	require.NoError(t, tx.Rollback(ctx))
	login, limit := f.attrs(t, p.BrokerRole())
	require.True(t, login)
	require.Equal(t, 4, limit)
	login, limit = f.attrs(t, p.LoginRole())
	require.False(t, login)
	require.Zero(t, limit)
	retry, err := f.sw.Kill(ctx, killPrincipal(p))
	require.NoError(t, err)
	require.True(t, retry.Verified)
	require.Zero(t, retry.TokensRevoked)
	login, limit = f.attrs(t, p.BrokerRole())
	require.False(t, login)
	require.Zero(t, limit)
}

func TestManualRoleAuditSurvivesControlOutage(t *testing.T) {
	f, p := manualGuard(t)
	ctx, saved := t.Context(), f.store
	f.store = NewStore(nil)
	f.rebuild(t)
	rep, err := f.sw.Kill(ctx, killPrincipal(p))
	require.NoError(t, err)
	require.Zero(t, rep.KillID)
	require.Contains(t, rep.ControlError, ErrUnavailable.Error())
	require.True(t, rep.Verified)
	require.Len(t, rep.Databases, 1)
	require.Equal(t, 2, rep.Databases[0].RolesDisabled)
	require.Equal(t, StatusActive, mustGet(t, saved, p.ID).Status)
	_, _, err = f.sw.Frozen(ctx, p.ID, f.db)
	require.ErrorIs(t, err, ErrUnavailable)
	n, err := f.sw.ReconcileFallback(ctx)
	require.ErrorIs(t, err, ErrUnavailable)
	require.Zero(t, n)
	entries, err := f.fallback.Entries()
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, "(control)", entries[0].Database)
	require.Equal(t, p.ID, entries[0].PrincipalID)
	require.Equal(t, "failed", entries[0].Outcome)
	f.store = saved
	f.rebuild(t)
	for _, expected := range []int{1, 0} {
		n, err = f.sw.ReconcileFallback(ctx)
		require.NoError(t, err)
		require.Equal(t, expected, n)
	}
	var rows int
	err = f.super.QueryRow(ctx, `SELECT count(*) FROM sage.action_log
		WHERE action_type = 'guard_kill' AND principal_id = $1 AND outcome = 'failed'
		AND after_state->>'database' = '(control)'`, p.ID).Scan(&rows)
	require.NoError(t, err)
	require.Equal(t, 1, rows)
	require.Equal(t, StatusActive, mustGet(t, saved, p.ID).Status,
		"audit replay must never invent a successful control freeze")
}

// Invalid configuration must not be mistaken for a verified replica.
// Both DSNs fail before opening a connection. No live standby is needed.
func TestManualRoleIncompleteReplicaConfiguration(t *testing.T) {
	f, p := manualGuard(t)
	missing := Replica{Name: "missing"}
	bad := Replica{Name: "malformed", DSN: "postgres://[invalid"}
	f.targets[0].Replicas = []Replica{missing, bad, missing}
	f.rebuild(t)
	rep, err := f.sw.Kill(t.Context(), killPrincipal(p))
	require.NoError(t, err)
	require.False(t, rep.Verified)
	require.Empty(t, rep.ControlError)
	require.Len(t, rep.Databases, 1)
	db := rep.Databases[0]
	require.False(t, db.Verified)
	require.Equal(t, 2, db.RolesDisabled)
	login, limit := f.attrs(t, p.BrokerRole())
	require.False(t, login)
	require.Zero(t, limit)
	var configured []ReplicaReport
	for _, r := range db.Replicas {
		if r.Configured {
			configured = append(configured, r)
		}
	}
	require.Len(t, configured, 2)
	for i, name := range []string{missing.Name, bad.Name} {
		require.Equal(t, name, configured[i].Name)
		require.False(t, configured[i].Verified || configured[i].LoginsBlocked)
	}
	require.Contains(t, configured[0].Error, "dsn_env")
	require.Equal(t, "the replica's DSN does not parse", configured[1].Error)
}
