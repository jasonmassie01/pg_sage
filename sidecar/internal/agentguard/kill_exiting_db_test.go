package agentguard

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/testdb"
	"github.com/pg-sage/sidecar/internal/testsupport/require"
)

// pg_terminate_backend only signals: pg_stat_activity lists the backend,
// and the function reaches it again, until its process has exited. These
// tests hold one agent backend in its exit: it owns a temporary table that
// a superuser transaction has locked, so after the SIGTERM it waits for
// that lock while it drops its temporary objects (interrupts are held off
// during exit). That stands, without timing, for any backend slow to exit,
// as under CPU load: every verification pass of the kill finds it again,
// and it must still be ended once and counted once. These tests drive the
// kill's own steps (Kill, checkPrimary, a replica's contain and check);
// kill_signalled_db_test.go tests its record of signalled backends.
//
// No concurrent access tests: one server's record of signalled backends is
// used by one goroutine at a time (its cluster's run, then verify after
// runClusters waits); TestKill_ConcurrentNoDeadlock covers concurrent kills.

// newExitKill is a kill switch over the fixture database on every
// supported version (newKillFixture needs PostgreSQL 16 for Guard's role
// manager): pg_sage's role is a non-superuser with CREATEROLE,
// pg_signal_backend and pg_monitor; the kill runs the direct path and
// verifies for one second.
func newExitKill(t *testing.T) *killFixture {
	t.Helper()
	super := livePool(t)
	testdb.LockAgentRoles(t)
	f := &killFixture{roleFixture: &roleFixture{super: super, store: NewStore(super),
		dsn: testdb.SkipUnlessLive(t)}, memory: &fakeMemory{}}
	f.db = currentDatabase(t, super)
	f.admin = f.createAdmin(t)
	m, err := NewRoleManager(f.store, testKeyring(t), DefaultRoleConfig())
	require.NoError(t, err)
	f.manager = m
	f.grantSignal(t, true)
	f.grantRole(t, "pg_monitor")
	f.cfg = DefaultKillConfig()
	f.cfg.VerifyTimeout = time.Second
	f.fallback = NewFallbackLog(filepath.Join(t.TempDir(), "kill-fallback.log"))
	f.targets = []KillTarget{{Name: f.db, Pool: f.admin, ClusterKey: "exit-" + f.db}}
	f.rebuild(t)
	return f
}

// manualPrincipal is a principal whose broker role pg_sage's role creates
// by hand, with CONNECT and TEMPORARY on the fixture database granted by
// the superuser (so dropAnyVersion can drop it on every version).
func (f *killFixture) manualPrincipal(t *testing.T) (Principal, string) {
	t.Helper()
	ctx := context.Background()
	sponsor := createUser(t, f.super, "admin")
	p := newPrincipal(t, f.store, &sponsor)
	role, password := p.BrokerRole(), "exit-pw"
	trackRole(role)
	_, err := f.admin.Exec(ctx, "CREATE ROLE "+ident(role)+" LOGIN PASSWORD '"+password+"'")
	require.NoError(t, err)
	t.Cleanup(func() { f.dropAnyVersion(t, role) })
	_, err = f.super.Exec(ctx, "GRANT CONNECT, TEMPORARY ON DATABASE "+ident(f.db)+" TO "+
		ident(role))
	require.NoError(t, err)
	return p, password
}

// dropAnyVersion ends a role's sessions, then drops its grants and the role
// (roleFixture.dropRole's GRANT ... WITH INHERIT needs PostgreSQL 16).
func (f *killFixture) dropAnyVersion(t *testing.T, role string) {
	ctx := context.Background()
	_, _ = f.super.Exec(ctx, "SELECT pg_terminate_backend(pid) FROM pg_stat_activity "+
		"WHERE usename = $1", role)
	if err := waitGone(ctx, f.super, "usename = $1", role); err != nil {
		t.Errorf("cleanup of role %s: %v", role, err)
		return
	}
	for _, st := range []string{"DROP OWNED BY " + ident(role), "DROP ROLE " + ident(role)} {
		if _, err := f.super.Exec(ctx, st); err != nil {
			t.Errorf("cleanup of role %s: %s: %v", role, st, err)
			return
		}
	}
	untrackRole(role)
}

// signalOnly is a pool as a role that may signal backends
// (pg_signal_backend) but not read other roles' session details (no
// pg_read_all_stats), so backend_start reads NULL for agent sessions: an
// action identity (action_dsn) without the grant its script suggests.
func (f *killFixture) signalOnly(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	role := fmt.Sprintf("g1kill_signal_%d_%d", time.Now().UnixNano()%1e9, adminSeq.Add(1))
	_, err := f.super.Exec(ctx, "CREATE ROLE "+role+" LOGIN PASSWORD 'signal-pw'")
	require.NoError(t, err)
	t.Cleanup(func() { f.dropAnyVersion(t, role) })
	for _, st := range []string{"GRANT CONNECT ON DATABASE " + ident(f.db) + " TO " + role,
		"GRANT pg_signal_backend TO " + role} {
		_, err := f.super.Exec(ctx, st)
		require.NoError(t, err, st)
	}
	pool, err := pgxpool.New(ctx, withUser(t, f.dsn, role, "signal-pw"))
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

// exitHold is an agent session held in its exit (see the top of the file).
type exitHold struct {
	pid  int
	conn *pgx.Conn
	tx   pgx.Tx
	once sync.Once
	err  error
}

// holdExit opens a session as role, makes it own a temporary table and
// locks that table in a superuser transaction until release.
func (f *killFixture) holdExit(t *testing.T, role, password string) *exitHold {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, withUser(t, f.dsn, role, password))
	require.NoError(t, err)
	h := &exitHold{conn: conn}
	t.Cleanup(func() {
		if err := h.release(f.super); err != nil {
			t.Errorf("exit hold: %v", err)
		}
	})
	_, err = conn.Exec(ctx, "CREATE TEMP TABLE kill_exit_hold (x int)")
	require.NoError(t, err)
	var nsp string
	require.NoError(t, conn.QueryRow(ctx, `SELECT pg_backend_pid(),
		pg_my_temp_schema()::regnamespace::text`).Scan(&h.pid, &nsp))
	h.tx, err = f.super.Begin(ctx)
	require.NoError(t, err)
	_, err = h.tx.Exec(ctx, "LOCK TABLE "+nsp+".kill_exit_hold IN ACCESS SHARE MODE")
	require.NoError(t, err)
	return h
}

// unlock ends only the superuser's lock: a backend that was signalled then
// finishes its exit and leaves; one never signalled stays, its connection
// still open.
func (h *exitHold) unlock(t *testing.T) {
	t.Helper()
	require.NoError(t, h.tx.Rollback(context.Background()))
}

// release ends the hold and the session and waits until the backend has
// left pg_stat_activity.
func (h *exitHold) release(super *pgxpool.Pool) error {
	h.once.Do(func() {
		ctx := context.Background()
		if h.tx != nil {
			_ = h.tx.Rollback(ctx)
		}
		_ = h.conn.Close(ctx)
		h.err = waitGone(ctx, super, "pid = $1", h.pid)
	})
	return h.err
}

// waitGone waits up to 10 s until no pg_stat_activity row matches where
// (a predicate on $1).
func waitGone(ctx context.Context, q rowQuerier, where string, arg any) error {
	deadline := time.Now().Add(10 * time.Second)
	for {
		var n int
		err := q.QueryRow(ctx, "SELECT count(*)::int FROM pg_stat_activity WHERE "+where,
			arg).Scan(&n)
		if err != nil || n == 0 {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%d backend(s) with %s, $1 = %v, still listed after 10 s",
				n, where, arg)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// signalIdentities are the roles a kill can signal as: pg_sage's own,
// which reads backend_start through pg_monitor, and an action identity
// that cannot read it (hidden).
var signalIdentities = []struct {
	name   string
	signal func(*killFixture, *testing.T) *pgxpool.Pool
	hidden bool
}{
	{"pg_sage role", func(*killFixture, *testing.T) *pgxpool.Pool { return nil }, false},
	{"action identity without pg_read_all_stats", (*killFixture).signalOnly, true},
}

// exitCase is one identity's setup: the switch signals as that identity,
// and p's broker session is held in its exit.
func exitCase(t *testing.T, signal func(*killFixture, *testing.T) *pgxpool.Pool) (
	*killFixture, Principal, string, *exitHold) {
	t.Helper()
	f := newExitKill(t)
	pool := signal(f, t)
	f.targets[0].SignalPool = pool
	f.rebuild(t)
	p, password := f.manualPrincipal(t)
	held := f.holdExit(t, p.BrokerRole(), password)
	if pool != nil {
		var hidden bool
		require.NoError(t, pool.QueryRow(context.Background(), `SELECT backend_start IS NULL
			FROM pg_stat_activity WHERE pid = $1`, held.pid).Scan(&hidden))
		require.True(t, hidden, "the action identity must not read backend_start")
	}
	return f, p, password, held
}

// Kill, as the API runs it: the held backend is ended once and counted
// once, and the database is reported unverified while it is still there.
func TestKill_CountsAnExitingBackendOnce(t *testing.T) {
	for _, id := range signalIdentities {
		t.Run(id.name, func(t *testing.T) {
			f, p, _, held := exitCase(t, id.signal)
			rep, err := f.sw.Kill(context.Background(), killPrincipal(p))
			require.NoError(t, err)
			require.Equal(t, 1, countBackends(t, f.super, p.BrokerRole()),
				"the backend outlived the verification: the race window held")
			require.Len(t, rep.Databases, 1)
			db := rep.Databases[0]
			require.Equal(t, 1, db.BackendsTerminated, "one backend: ended and counted once")
			require.Equal(t, 1, db.RolesDisabled)
			require.True(t, db.Direct)
			require.Empty(t, db.Error)
			require.False(t, db.Verified, "a backend still exiting is not verified")
			require.False(t, rep.Verified)
			require.NoError(t, held.release(f.super))
			require.Equal(t, 0, countBackends(t, f.super, p.BrokerRole()))
		})
	}
}

// requirePass runs one verification pass on the primary and checks its
// verdict and the running count.
func requirePass(t *testing.T, r *clusterRun, clean bool, terminated int, msg string) {
	t.Helper()
	gotClean, settled := r.checkPrimary(context.Background())
	require.Equal(t, clean, gotClean, msg)
	require.Equal(t, clean, settled, msg)
	require.Equal(t, terminated, r.dbs[0].BackendsTerminated, msg)
}

// raceKill re-enables p's broker role (a concurrent change) and opens a
// busy session as it, which no pass has signalled yet.
func (f *killFixture) raceKill(t *testing.T, p Principal, password string) *brokerStatement {
	t.Helper()
	_, err := f.super.Exec(context.Background(), "ALTER ROLE "+ident(p.BrokerRole())+
		" LOGIN CONNECTION LIMIT -1")
	require.NoError(t, err)
	late := f.sleepAs(t, f.super, f.dsn, p.BrokerRole(), password, 30)
	f.waitBackend(t, f.super, p.BrokerRole(), 2)
	return late
}

// Verification pass by pass (checkPrimary): the held backend is not counted
// again; a backend that raced the kill is ended and counted, and its role
// disabled again; once both are gone the primary is clean.
func TestKill_VerifyCountsEachBackendOnce(t *testing.T) {
	for _, id := range signalIdentities {
		t.Run(id.name, func(t *testing.T) {
			f, p, password, held := exitCase(t, id.signal)
			ctx := context.Background()
			k := killScope{actionType: "guard_kill", scope: KillScopePrincipal,
				ids: []string{p.ID}, reason: "exit", actor: "admin@example.com"}
			r := newClusterRun(f.sw, k, f.targets[0].ClusterKey, f.targets)
			r.contain(ctx)
			require.Equal(t, 1, r.dbs[0].BackendsTerminated)
			requirePass(t, r, false, 1, "the held backend is not counted again")
			requirePass(t, r, false, 1, "nor on the next pass")
			late := f.raceKill(t, p, password)
			requirePass(t, r, false, 2, "a backend that raced the kill is counted")
			require.True(t, terminatedOrCancelled(waitDone(t, late, 10*time.Second)))
			login, _ := f.attrs(t, p.BrokerRole())
			require.False(t, login, "the re-enabled role is disabled again")
			require.NoError(t, held.release(f.super))
			require.NoError(t, waitGone(ctx, f.super, "usename = $1", p.BrokerRole()))
			requirePass(t, r, true, 2, "clean once both are gone")
			require.Empty(t, r.dbs[0].Error)
		})
	}
}

// A configured replica counts the same way (replicaRun.contain, then
// check). The replica is the primary itself: these steps only read
// pg_stat_activity and pg_roles and signal backends, as on a standby.
func TestKill_ReplicaCountsAnExitingBackendOnce(t *testing.T) {
	f := newExitKill(t)
	p, password := f.manualPrincipal(t)
	held := f.holdExit(t, p.BrokerRole(), password)
	ctx := context.Background()
	rr := f.sw.openReplica(ctx, f.db, Replica{Name: "self",
		DSN: withUser(t, f.dsn, f.adminName, "admin-pw")})
	t.Cleanup(rr.close)
	require.NotNil(t, rr.conn, rr.report.Error)
	k := killScope{actionType: "guard_kill", scope: KillScopePrincipal, ids: []string{p.ID}}
	rr.contain(ctx, k, "")
	require.Equal(t, 1, rr.report.BackendsTerminated)
	// The primary's NOLOGIN, replayed.
	_, err := f.super.Exec(ctx, "ALTER ROLE "+ident(p.BrokerRole())+
		" NOLOGIN CONNECTION LIMIT 0")
	require.NoError(t, err)
	require.False(t, rr.check(ctx, k, ""), "the held backend is still there")
	require.Equal(t, 1, rr.report.BackendsTerminated, "and is not counted again")
	require.False(t, rr.check(ctx, k, ""))
	require.Equal(t, 1, rr.report.BackendsTerminated, "nor on the next pass")
	require.NoError(t, held.release(f.super))
	require.True(t, rr.check(ctx, k, ""), rr.report.Error)
	require.Equal(t, 1, rr.report.BackendsTerminated)
	require.True(t, rr.report.LoginsBlocked)
	require.Empty(t, rr.report.Error)
}
