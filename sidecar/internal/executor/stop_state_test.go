package executor

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/policy"
)

func stateReader(state EmergencyStopState, err error) func(context.Context) (
	EmergencyStopState, error) {
	return func(context.Context) (EmergencyStopState, error) { return state, err }
}

func TestStopStateHasThreeAnswers(t *testing.T) {
	boom := errors.New("statement timeout")
	for _, tc := range []struct {
		name  string
		state EmergencyStopState
		err   error
		want  StopRead
	}{
		{"clear", EmergencyStopState{}, nil, StopClear},
		{"set", EmergencyStopState{Stopped: true}, nil, StopSet},
		{"unreadable", EmergencyStopState{}, boom, StopUnknown},
		{"unreadable with a leftover value", EmergencyStopState{Stopped: true}, boom,
			StopUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := New(nil, config.DefaultConfig(), time.Time{}, nopLog)
			e.WithStopReader(stateReader(tc.state, tc.err))
			got, err := e.StopState(context.Background())
			if got != tc.want || !errors.Is(err, tc.err) {
				t.Fatalf("StopState = %v, %v; want %v, %v", got, err, tc.want, tc.err)
			}
		})
	}
	var zero StopRead
	if zero != StopUnknown {
		t.Fatal("the zero StopRead must be StopUnknown, never clear")
	}
}

// Nil/empty and error propagation: no pool and a dead server are unknown.
func TestStopStateWithoutADatabaseIsUnknown(t *testing.T) {
	for name, pool := range map[string]*pgxpool.Pool{"no pool": nil,
		"dead server": lazyPool(t, "nobody")} {
		e := New(pool, config.DefaultConfig(), time.Time{}, nopLog)
		if got, err := e.StopState(context.Background()); got != StopUnknown || err == nil {
			t.Errorf("%s: StopState = %v, %v; want StopUnknown and an error", name, got, err)
		}
	}
}

// The gate blocks both, and records each under its own reason: an unread
// switch is never stored as a stop.
func TestRuntimeStateTellsUnknownFromStopped(t *testing.T) {
	e := New(nil, config.DefaultConfig(), time.Time{}, nopLog)
	e.WithStopReader(stateReader(EmergencyStopState{}, errors.New("timeout")))
	s := e.standingRuntimeState(context.Background(), policy.ActionRequest{})
	if s.EmergencyStop || !s.StopUnknown {
		t.Fatalf("unreadable: stop=%v unknown=%v", s.EmergencyStop, s.StopUnknown)
	}
	e.WithStopReader(stateReader(EmergencyStopState{Stopped: true}, nil))
	s = e.standingRuntimeState(context.Background(), policy.ActionRequest{})
	if !s.EmergencyStop || s.StopUnknown {
		t.Fatalf("set: stop=%v unknown=%v", s.EmergencyStop, s.StopUnknown)
	}
	gate := policy.NewGate(policy.GateConfig{Runtime: func(context.Context,
		policy.ActionRequest) (policy.RuntimeState, error) {
		return policy.RuntimeState{ExecutorEnabled: true, StopUnknown: true}, nil
	}})
	d := gate.Authorize(context.Background(), policy.ActionRequest{SQL: "ANALYZE public.t"})
	if d.Verdict != policy.VerdictBlocked || d.Reason != policy.ReasonStopUnknown {
		t.Fatalf("gate = %s %s, want blocked stop_unknown", d.Verdict, d.Reason)
	}
}

func TestReadyToStart(t *testing.T) {
	const build = "CREATE INDEX CONCURRENTLY ix ON public.t (a)"
	const signal = "SELECT pg_cancel_backend(42)"
	free := func(n int, err error) func(context.Context) (int, error) {
		return func(context.Context) (int, error) { return n, err }
	}
	clear := stateReader(EmergencyStopState{}, nil)
	unread := stateReader(EmergencyStopState{}, errors.New("timeout"))
	for _, tc := range []struct {
		name, sql string
		read      func(context.Context) (EmergencyStopState, error)
		free      func(context.Context) (int, error)
		want      error
		code      string
	}{
		{"ready at the limit", build, clear, free(6, nil), nil, ""},
		{"one short", build, clear, free(5, nil), ErrNoConnections, "connections"},
		{"negative", build, clear, free(-3, nil), ErrNoConnections, "connections"},
		{"count unreadable", build, clear, free(0, errors.New("x")), ErrNoConnections,
			"connections"},
		{"switch unreadable", build, unread, free(99, nil), ErrStopUnknown, "stop_unknown"},
		{"switch unreadable wins", build, unread, free(0, nil), ErrStopUnknown, "stop_unknown"},
		// Ending a session is how a person frees connections.
		{"a signal needs none", signal, clear, free(0, nil), nil, ""},
		{"a signal needs the switch", signal, unread, free(0, nil), ErrStopUnknown,
			"stop_unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := New(nil, config.DefaultConfig(), time.Time{}, nopLog)
			e.WithStopReader(tc.read)
			e.WithFreeConnections(tc.free)
			err := e.ReadyToStart(context.Background(), tc.sql)
			if !errors.Is(err, tc.want) || StartHoldCode(err) != tc.code {
				t.Fatalf("ReadyToStart = %v (code %q), want %v (%q)", err, StartHoldCode(err),
					tc.want, tc.code)
			}
		})
	}
	// A stop that is on is the gate's refusal, not a hold.
	e := New(nil, config.DefaultConfig(), time.Time{}, nopLog)
	e.WithStopReader(stateReader(EmergencyStopState{Stopped: true}, nil))
	e.WithFreeConnections(free(9, nil))
	if err := e.ReadyToStart(context.Background(), build); err != nil {
		t.Fatalf("ReadyToStart during a stop = %v, want the gate to refuse it", err)
	}
}

// The free-connection query counts the server's real sessions.
func TestFreeConnectionsCountsSessions(t *testing.T) {
	pool, ctx := requireDB(t)
	e := New(pool, config.DefaultConfig(), time.Time{}, nopLog)
	before, err := e.freeConnections(ctx)
	if err != nil || before <= 0 {
		t.Fatalf("free = %d, %v", before, err)
	}
	const extra = 12
	cfg := pool.Config()
	cfg.MaxConns, cfg.MinConns = extra, 0
	more, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer more.Close()
	for range extra {
		c, err := more.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
	}
	after, err := e.freeConnections(ctx)
	// Other test sessions come and go; ours alone move the count by 12.
	if err != nil || before-after < extra/2 || before-after > extra+30 {
		t.Fatalf("free went from %d to %d (%v) after %d more sessions", before, after, err, extra)
	}
}

func TestPoolsRouteEachUser(t *testing.T) {
	read, control := lazyPool(t, "read"), lazyPool(t, "control")
	lease, change := lazyPool(t, "lease"), lazyPool(t, "change")
	e := New(read, config.DefaultConfig(), time.Time{}, nopLog)
	if e.controlDB() != read || e.leaseDB() != read || e.actionDB() != read ||
		e.signalDB() != read {
		t.Fatal("without pools every user keeps the one pool")
	}
	e.WithPools(Pools{Control: control, Lease: lease, Change: change})
	if e.controlDB() != control || e.leaseDB() != lease || e.actionDB() != change ||
		e.pool != read {
		t.Fatal("a user is on another pool than section 6.1 names")
	}
	if e.signalDB() != control {
		t.Fatal("a signal must not need a connection of the running change")
	}
	if e.HasActionIdentity() {
		t.Fatal("the change pool alone is no separate identity")
	}
	if cfg := e.rollbackMonitorConfig(nil); cfg.ActionPool != change {
		t.Fatal("an undo runs on the change pool")
	}
	actor := lazyPool(t, "actor")
	e.WithActionPool(actor)
	if e.actionDB() != actor || e.signalDB() != actor || !e.HasActionIdentity() {
		t.Fatal("with action_dsn changes and signals run as that role")
	}
}

// One change at a time; a signal takes no place (section 6.1).
func TestOneChangeAtATime(t *testing.T) {
	if maxConcurrentDDL != 1 || ActionPoolMaxConns() != 3 || LeasePoolMaxConns() != 1 {
		t.Fatalf("concurrency %d, change pool %d, lease pool %d; want 1, 3, 1",
			maxConcurrentDDL, ActionPoolMaxConns(), LeasePoolMaxConns())
	}
	e := New(nil, config.DefaultConfig(), time.Time{}, nopLog)
	release, err := e.manualSlot(context.Background(), "ANALYZE public.t")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := e.manualSlot(ctx, "ANALYZE public.t"); err == nil {
		t.Fatal("a second change got a place")
	}
	free, err := e.manualSlot(ctx, "SELECT pg_terminate_backend(7)")
	if err != nil {
		t.Fatalf("a signal waited for the running change: %v", err)
	}
	free()
}

func TestConcurrentIndexLockTimeout(t *testing.T) {
	const def, minutes15 = config.DefaultLockTimeoutMs, 15 * 60 * 1000
	for _, tc := range []struct {
		action string
		safety int
		want   int
	}{
		{"create_index_concurrently", def, minutes15},
		{"reindex_concurrently", def, minutes15},
		{"drop_unused_index", def, minutes15},
		{"revert_created_index", def, minutes15},
		{"create_index_concurrently", 2000, 2000}, // the operator's own limit
		{"vacuum_table", def, def},                // waits like everybody else
		{"analyze_table", def, def},
		{"alter_table", def, def},
	} {
		if got := ddlLockTimeoutMS(tc.action, tc.safety, 0); got != tc.want {
			t.Errorf("%s with %d ms = %d, want %d", tc.action, tc.safety, got, tc.want)
		}
	}
}
