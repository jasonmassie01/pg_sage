package fleet

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/executor"
	"github.com/pg-sage/sidecar/internal/testdb"
)

// CHG-01: with the default pool size an approved index build outlives an
// open transaction. The stop reader used to compete with the build for the
// two connections, and its failed read cancelled the build as an
// "emergency stop" (API-01, RUNTIME-15).

// buildFixture is one monitored database as the sidecar runs it: a read
// pool of the default size, an executor behind the standing gate, and the
// manager's stop reconcile.
type buildFixture struct {
	admin   *pgxpool.Pool
	mgr     *DatabaseManager
	inst    *DatabaseInstance
	finding int
	user    int
	sql     string
	log     *syncLog
}

const buildTable = "public.chg01_items"

func newBuildFixture(t *testing.T) *buildFixture {
	t.Helper()
	ctx := context.Background()
	admin := isolatedStopDB(t)
	for _, stmt := range []string{
		"CREATE TABLE " + buildTable + " (id int PRIMARY KEY, order_id int NOT NULL)",
		"INSERT INTO " + buildTable + " SELECT g, g % 100 FROM generate_series(1, 2000) g",
	} {
		if _, err := admin.Exec(ctx, stmt); err != nil {
			t.Fatalf("setup %q: %v", stmt, err)
		}
	}
	f := &buildFixture{admin: admin, log: &syncLog{},
		sql: "CREATE INDEX CONCURRENTLY chg01_order_ix ON " + buildTable + " (order_id)"}
	if err := admin.QueryRow(ctx, `INSERT INTO sage.users (email, password, role)
		VALUES ('op@example.com', 'x', 'admin') RETURNING id`).Scan(&f.user); err != nil {
		t.Fatalf("user: %v", err)
	}
	if err := admin.QueryRow(ctx, `INSERT INTO sage.findings (category, severity,
		object_type, object_identifier, title, detail, recommendation, recommended_sql,
		rollback_sql, status) VALUES ('missing_fk_index', 'warning', 'table', $1, 'fk', '{}',
		'add an index', $2, 'DROP INDEX CONCURRENTLY IF EXISTS public.chg01_order_ix',
		'open') RETURNING id`, buildTable, f.sql).Scan(&f.finding); err != nil {
		t.Fatalf("finding: %v", err)
	}
	f.start(t)
	return f
}

func (f *buildFixture) start(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	pc := f.admin.Config()
	pc.MaxConns = int32(config.DefaultPGMaxConnections)
	read, err := pgxpool.NewWithConfig(ctx, pc)
	if err != nil {
		t.Fatalf("read pool: %v", err)
	}
	t.Cleanup(read.Close)
	cfg := config.DefaultConfig()
	cfg.Trust.Level = "advisory"
	ex := executor.New(read, cfg, time.Time{}, f.log.add)
	if err := ex.EnableStandingPolicyWithStore(ctx, read, cfg.Policy.Profile, nil); err != nil {
		t.Fatalf("policy: %v", err)
	}
	f.mgr = NewManager(cfg)
	f.inst = &DatabaseInstance{Name: "shop", Pool: read, Executor: ex,
		Config: config.DatabaseConfig{Name: "shop"}, Status: &InstanceStatus{Connected: true}}
	attachTestPools(t, f.inst)
	f.mgr.RegisterInstance(f.inst)
}

func (f *buildFixture) reconcile(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.mgr.RunStopReconcile(ctx, StopReconcileInterval); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
}

// holdWriter leaves a writer's transaction open on the table for d.
func (f *buildFixture) holdWriter(t *testing.T, d time.Duration) {
	t.Helper()
	tx, err := f.admin.Begin(context.Background())
	if err != nil {
		t.Fatalf("writer: %v", err)
	}
	if _, err := tx.Exec(context.Background(), "UPDATE "+buildTable+
		" SET order_id = order_id WHERE id = 1"); err != nil {
		t.Fatalf("writer: %v", err)
	}
	done := make(chan struct{})
	timer := time.AfterFunc(d, func() { _ = tx.Commit(context.Background()); close(done) })
	t.Cleanup(func() {
		if !timer.Stop() {
			<-done
			return
		}
		_ = tx.Rollback(context.Background())
	})
}

type buildResult struct {
	id   int64
	err  error
	took time.Duration
}

func (f *buildFixture) build() <-chan buildResult {
	out := make(chan buildResult, 1)
	go func() {
		start := time.Now()
		id, err := f.inst.Executor.ExecuteManual(context.Background(), f.finding, f.sql,
			"DROP INDEX CONCURRENTLY IF EXISTS public.chg01_order_ix", &f.user)
		out <- buildResult{id: id, err: err, took: time.Since(start)}
	}()
	return out
}

func (f *buildFixture) indexes(t *testing.T) string {
	t.Helper()
	var got string
	if err := f.admin.QueryRow(context.Background(), `SELECT COALESCE(string_agg(
		indexrelid::regclass::text || ':' || indisvalid, ',' ORDER BY 1), '') FROM pg_index
		WHERE indrelid = $1::regclass AND NOT indisprimary`, buildTable).Scan(&got); err != nil {
		t.Fatalf("read indexes: %v", err)
	}
	return strings.ReplaceAll(got, "public.", "")
}

func TestBuildSurvivesAnOpenTransactionOnTheDefaultPool(t *testing.T) {
	testdb.SkipUnlessLive(t)
	for _, hold := range []time.Duration{25 * time.Second, 40 * time.Second} {
		t.Run(fmt.Sprint(hold), func(t *testing.T) {
			f := newBuildFixture(t)
			f.reconcile(t)
			f.holdWriter(t, hold)
			res := <-f.build()
			if res.err != nil || res.id <= 0 {
				t.Fatalf("after %s: id=%d err=%v; indexes %q", res.took, res.id, res.err,
					f.indexes(t))
			}
			if res.took < hold-2*time.Second {
				t.Fatalf("the build took %s and never waited for the writer", res.took)
			}
			if got := f.indexes(t); got != "chg01_order_ix:true" {
				t.Fatalf("indexes = %q, want one valid index", got)
			}
			if f.mgr.InstanceStopped(f.inst) || f.log.has("emergency stop") {
				t.Fatalf("a stop nobody pressed: %q", f.log.text())
			}
		})
	}
}

var errFlagUnread = errors.New("test: the flag cannot be read")

// unreadable makes every reader of the flag fail, the reconcile and the
// executor alike, and counts the reads.
func (f *buildFixture) unreadable() *atomic.Int32 {
	var reads atomic.Int32
	read := func(context.Context) (executor.EmergencyStopState, error) {
		reads.Add(1)
		return executor.EmergencyStopState{}, errFlagUnread
	}
	f.mgr.mu.Lock()
	f.mgr.readStop = func(ctx context.Context, _ *DatabaseInstance) (
		executor.EmergencyStopState, error) {
		return read(ctx)
	}
	f.mgr.mu.Unlock()
	f.inst.Executor.WithStopReader(read)
	return &reads
}

func (f *buildFixture) configRow(t *testing.T) string {
	t.Helper()
	var got string
	if err := f.admin.QueryRow(context.Background(), `SELECT value || ' by ' ||
		COALESCE(updated_by, '') || ' ' || xmin::text FROM sage.config
		WHERE key = 'emergency_stop'`).Scan(&got); err != nil {
		t.Fatalf("read emergency_stop: %v", err)
	}
	return got
}

func (f *buildFixture) waitBuilding(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var n int
		if err := f.admin.QueryRow(context.Background(), `SELECT count(*)
			FROM pg_stat_progress_create_index
			WHERE datname = current_database()`).Scan(&n); err != nil {
			t.Fatalf("progress: %v", err)
		}
		if n > 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the build never started")
}

// Accept 2: thirty failed reads in a row during a build neither stop it nor
// are stored or shown as a stop; a second change is refused.
func TestUnreadableStopFlagKeepsTheRunningBuild(t *testing.T) {
	f := newBuildFixture(t)
	before := f.configRow(t)
	f.holdWriter(t, 8*time.Second)
	building := f.build()
	f.waitBuilding(t)
	reads := f.unreadable()
	for range 30 {
		f.mgr.ReconcileStops(context.Background())
	}
	if reads.Load() < 30 {
		t.Fatalf("the reconcile read the flag %d times, want 30", reads.Load())
	}
	if f.mgr.InstanceStopped(f.inst) || !f.mgr.StopUnknown(f.inst) {
		t.Fatalf("stopped=%v unknown=%v, want an unknown switch and no stop",
			f.mgr.InstanceStopped(f.inst), f.mgr.StopUnknown(f.inst))
	}
	second := <-f.build()
	if !errors.Is(second.err, executor.ErrStopUnknown) || second.id != 0 {
		t.Fatalf("a second change = id %d err %v, want ErrStopUnknown", second.id, second.err)
	}
	if res := <-building; res.err != nil || res.id <= 0 {
		t.Fatalf("the running build ended with id=%d err=%v", res.id, res.err)
	}
	if got := f.indexes(t); got != "chg01_order_ix:true" {
		t.Fatalf("indexes = %q, want one valid index", got)
	}
	if after := f.configRow(t); after != before {
		t.Fatalf("sage.config changed from %q to %q", before, after)
	}
}

// Accept 2, second half: an unreadable first read is unknown, not a stop.
// Nothing starts until a read succeeds, and then changes run without a
// "resume".
func TestUnreadableFlagAtStartUpIsUnknownNotStopped(t *testing.T) {
	f := newBuildFixture(t)
	before := f.configRow(t)
	fresh := NewManager(config.DefaultConfig())
	f.mgr = fresh
	f.unreadable()
	fresh.RegisterInstance(f.inst)
	if fresh.InstanceStopped(f.inst) || !fresh.StopUnknown(f.inst) || f.inst.StoppedBy != "" {
		t.Fatalf("stopped=%v by %q unknown=%v, want unknown only", fresh.InstanceStopped(f.inst),
			f.inst.StoppedBy, fresh.StopUnknown(f.inst))
	}
	if res := <-f.build(); !errors.Is(res.err, executor.ErrStopUnknown) {
		t.Fatalf("a change started with an unread switch: id=%d err=%v", res.id, res.err)
	}
	if got := f.indexes(t); got != "" || f.configRow(t) != before {
		t.Fatalf("indexes %q, config %q, want nothing run or stored", got, f.configRow(t))
	}
	fresh.mu.Lock()
	fresh.readStop = nil
	fresh.mu.Unlock()
	f.inst.Executor.WithStopReader(nil)
	fresh.ReconcileStops(context.Background())
	if fresh.StopUnknown(f.inst) {
		t.Fatal("a successful read left the switch unknown")
	}
	if res := <-f.build(); res.err != nil {
		t.Fatalf("after a successful read: %v", res.err)
	}
}

// Accept 3: a stop written in SQL cancels the build within 12 s, the
// ledger says so, and nothing starts until it is cleared.
func TestSQLStopCancelsTheRunningBuild(t *testing.T) {
	f := newBuildFixture(t)
	f.reconcile(t)
	f.holdWriter(t, 40*time.Second)
	building := f.build()
	f.waitBuilding(t)
	setFlag := func(v bool) {
		if _, err := f.admin.Exec(context.Background(),
			"SELECT sage.emergency_stop($1, 'dba')", v); err != nil {
			t.Fatalf("set the flag: %v", err)
		}
	}
	setFlag(true)
	pressed := time.Now()
	res := <-building
	if took := time.Since(pressed); took > 12*time.Second {
		t.Fatalf("the stop took %s, want at most 12s", took)
	}
	if !errors.Is(res.err, executor.ErrEmergencyStop) {
		t.Fatalf("the stopped build = %v, want ErrEmergencyStop", res.err)
	}
	var reason, outcome string
	if err := f.admin.QueryRow(context.Background(), `SELECT outcome,
		COALESCE(rollback_reason, '') FROM sage.action_log ORDER BY id DESC LIMIT 1`).
		Scan(&outcome, &reason); err != nil {
		t.Fatalf("ledger: %v", err)
	}
	if outcome != "failed" || !strings.HasPrefix(reason, "emergency stop") {
		t.Fatalf("ledger = %s %q, want failed, 'emergency stop…'", outcome, reason)
	}
	if again := <-f.build(); again.err == nil || again.id != 0 {
		t.Fatal("a change started while the stop was on")
	}
	setFlag(false)
	deadline := time.Now().Add(15 * time.Second)
	for f.mgr.InstanceStopped(f.inst) && time.Now().Before(deadline) {
		f.mgr.ReconcileStops(context.Background())
		time.Sleep(100 * time.Millisecond)
	}
	if f.mgr.InstanceStopped(f.inst) || !f.inst.Executor.ExecutorEnabled() {
		t.Fatal("still stopped after the flag was cleared")
	}
}

// Accept 4: the pools are bounded as section 6.1 says.
func TestOpenPoolsSizesAndSettings(t *testing.T) {
	f := newBuildFixture(t)
	sizes := map[string]int32{"control": f.inst.Control.Config().MaxConns,
		"read": f.inst.Pool.Config().MaxConns, "lease": f.inst.Lease.Config().MaxConns,
		"change": f.inst.Change.Config().MaxConns}
	want := map[string]int32{"control": 2, "read": 2, "lease": 1, "change": 3}
	for name, n := range want {
		if sizes[name] != n {
			t.Errorf("%s pool MaxConns = %d, want %d", name, sizes[name], n)
		}
	}
	mins := [3]int32{f.inst.Control.Config().MinConns, f.inst.Lease.Config().MinConns,
		f.inst.Change.Config().MinConns}
	if mins != [3]int32{1, 0, 0} {
		t.Errorf("MinConns control, lease, change = %v, want 1, 0, 0", mins)
	}
	if f.inst.Executor.HasActionIdentity() {
		t.Error("HasActionIdentity is true without action_dsn")
	}
	for name, p := range map[string]*pgxpool.Pool{"control": f.inst.Control,
		"change": f.inst.Change} {
		var timeout, app string
		if err := p.QueryRow(context.Background(), `SELECT current_setting('statement_timeout'),
			current_setting('application_name')`).Scan(&timeout, &app); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if wantTimeout := map[string]string{"control": "5s", "change": "0"}[name]; timeout !=
			wantTimeout {
			t.Errorf("%s statement_timeout = %s, want %s", name, timeout, wantTimeout)
		}
	}
}

// Accept 4: a busy build uses at most 8 connections, and the read and the
// control pool stay usable beside it.
func TestABuildLeavesControlAndReadConnections(t *testing.T) {
	f := newBuildFixture(t)
	f.holdWriter(t, 5*time.Second)
	building := f.build()
	f.waitBuilding(t)
	for name, p := range map[string]*pgxpool.Pool{"control": f.inst.Control,
		"read": f.inst.Pool} {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		if err := p.Ping(ctx); err != nil {
			t.Errorf("%s pool is starved by the build: %v", name, err)
		}
		cancel()
	}
	open := f.inst.Control.Stat().TotalConns() + f.inst.Pool.Stat().TotalConns() +
		f.inst.Lease.Stat().TotalConns() + f.inst.Change.Stat().TotalConns()
	if open > 8 {
		t.Errorf("%d connections during a build, want at most 8", open)
	}
	if n := f.inst.Lease.Stat().AcquiredConns(); n != 1 {
		t.Errorf("lease connections held = %d, want 1", n)
	}
	if res := <-building; res.err != nil {
		t.Fatalf("build: %v", res.err)
	}
}

// Accept 4: with 5 free connections a change waits, with 6 it runs.
func TestAChangeNeedsSixFreeConnections(t *testing.T) {
	f := newBuildFixture(t)
	f.inst.Executor.WithFreeConnections(func(context.Context) (int, error) { return 5, nil })
	res := <-f.build()
	if !errors.Is(res.err, executor.ErrNoConnections) || res.id != 0 {
		t.Fatalf("5 free: id=%d err=%v, want ErrNoConnections", res.id, res.err)
	}
	var leases int
	if err := f.admin.QueryRow(context.Background(),
		"SELECT count(*) FROM sage.change_lease").Scan(&leases); err != nil || leases != 0 {
		t.Fatalf("leases = %d (%v), want none taken", leases, err)
	}
	f.inst.Executor.WithFreeConnections(func(context.Context) (int, error) { return 6, nil })
	if res := <-f.build(); res.err != nil {
		t.Fatalf("6 free: %v", res.err)
	}
}

// Error propagation: a count that cannot be read never lets a change start.
func TestAnUnreadableConnectionCountHoldsTheChange(t *testing.T) {
	f := newBuildFixture(t)
	f.inst.Executor.WithFreeConnections(func(context.Context) (int, error) {
		return 0, errFlagUnread
	})
	res := <-f.build()
	if !errors.Is(res.err, executor.ErrNoConnections) || !errors.Is(res.err, errFlagUnread) {
		t.Fatalf("err = %v, want ErrNoConnections with its cause", res.err)
	}
}
