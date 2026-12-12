package executor

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The build watch's wait for the build to start (v2.6.0 e2e): a gated wait
// must end after hold, or a build waiting for the gate's connection (a
// change lease holds the other of the default two) never starts.

func newWatch() *buildWatch {
	return &buildWatch{pid: make(chan uint32, 1), done: make(chan struct{}),
		finished: make(chan struct{})}
}

func countingRelease() (func(), *atomic.Int32) {
	var n atomic.Int32
	return func() { n.Add(1) }, &n
}

func TestAwaitStartGatedBuildStartsWithinHold(t *testing.T) {
	w := newWatch()
	release, released := countingRelease()
	w.started(41)
	pid, gated, started := w.awaitStart(true, time.Minute, release)
	if pid != 41 || !gated || !started {
		t.Fatalf("awaitStart = (%d, %v, %v), want (41, true, true)", pid, gated, started)
	}
	if released.Load() != 0 {
		t.Fatalf("the gate was released %d times before its hold", released.Load())
	}
}

func TestAwaitStartReleasesTheGateAfterHold(t *testing.T) {
	w := newWatch()
	release, released := countingRelease()
	go func() {
		// The build gets a connection only once the gate has let go.
		for released.Load() == 0 {
			time.Sleep(time.Millisecond)
		}
		w.started(42)
	}()
	start := time.Now()
	pid, gated, started := w.awaitStart(true, 20*time.Millisecond, release)
	if pid != 42 || gated || !started {
		t.Fatalf("awaitStart = (%d, %v, %v), want (42, false, true)", pid, gated, started)
	}
	if n := released.Load(); n != 1 {
		t.Fatalf("gate released %d times, want once", n)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("the gated wait took %s, want about its 20ms hold", elapsed)
	}
}

func TestAwaitStartBuildReturnsBeforeStarting(t *testing.T) {
	for _, gated := range []bool{true, false} {
		w := newWatch()
		release, released := countingRelease()
		close(w.done)
		pid, stillGated, started := w.awaitStart(gated, time.Minute, release)
		if pid != 0 || stillGated || started {
			t.Fatalf("gated=%v: awaitStart = (%d, %v, %v), want (0, false, false)",
				gated, pid, stillGated, started)
		}
		if released.Load() != 0 {
			t.Fatalf("gated=%v: release called; the deferred release in run owns it", gated)
		}
	}
}

func TestAwaitStartUngatedWaitHasNoHold(t *testing.T) {
	w := newWatch()
	release, released := countingRelease()
	go func() {
		time.Sleep(30 * time.Millisecond)
		w.started(43)
	}()
	pid, gated, started := w.awaitStart(false, time.Millisecond, release)
	if pid != 43 || gated || !started {
		t.Fatalf("awaitStart = (%d, %v, %v), want (43, false, true)", pid, gated, started)
	}
	if released.Load() != 0 {
		t.Fatal("an ungated wait released a gate")
	}
}

// poolSpares counts unopened slots as free: a fresh two-connection pool can
// spare the gate and the build, never a third.
func TestPoolSparesCountsFreeSlots(t *testing.T) {
	cfg, err := pgxpool.ParseConfig("postgres://u:p@127.0.0.1:1/db?connect_timeout=1")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	cfg.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	defer pool.Close()
	if !poolSpares(pool, 2) {
		t.Fatal("an idle two-connection pool cannot spare two connections")
	}
	if poolSpares(pool, 3) {
		t.Fatal("a two-connection pool claims to spare three")
	}
}
