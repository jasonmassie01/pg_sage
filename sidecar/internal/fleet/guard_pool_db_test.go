package fleet

import (
	"context"
	"testing"

	"github.com/pg-sage/sidecar/internal/agentguard"
)

// On an install with one database the agent registry and the target share a
// read pool of two. An agent change needs a transaction and a receipt beside
// the registry's own connection, so it had to be refused every time.
// Parallel use of one pool is covered by agentguard's capacity tests.
func TestAnAgentChangeFitsTheDefaultPools(t *testing.T) {
	f := newBuildFixture(t)
	if n := f.inst.Pool.Config().MaxConns; n != 2 {
		t.Fatalf("read pool = %d, this test is about the default of 2", n)
	}
	guard := f.inst.GuardPool()
	if guard == f.inst.Pool || guard == f.inst.Control || guard == nil {
		t.Fatal("agent changes share the pool that holds the registry")
	}
	if c := guard.Config(); c.MaxConns != 2 || c.MinConns != 0 {
		t.Fatalf("guard pool = %d to %d connections, want 0 to 2", c.MinConns, c.MaxConns)
	}
	if n := guard.Stat().TotalConns(); n != 0 {
		t.Fatalf("%d connections before any agent change", n)
	}
	registry, err := f.inst.Pool.Acquire(t.Context()) // the principal hold
	if err != nil {
		t.Fatal(err)
	}
	defer registry.Release()
	ctx, release, err := agentguard.ReserveChange(t.Context(), guard, guard == f.inst.Pool)
	if err != nil {
		t.Fatalf("an agent change is refused: %v", err)
	}
	defer release()
	tx, err := guard.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := guard.Exec(t.Context(), "SELECT 1"); err != nil {
		t.Fatalf("no connection is left for the receipt: %v", err)
	}
}

func TestGuardPoolFallsBackToTheOnlyPool(t *testing.T) {
	f := newBuildFixture(t)
	bare := &DatabaseInstance{Pool: f.inst.Pool}
	if bare.GuardPool() != f.inst.Pool {
		t.Fatal("an instance without pools of its own has no guard pool")
	}
	if (&DatabaseInstance{}).GuardPool() != nil {
		t.Fatal("an unreachable database has a guard pool")
	}
}

func TestClosedPoolsIncludeTheGuardPool(t *testing.T) {
	f := newBuildFixture(t)
	pools, err := OpenPools(t.Context(), f.inst.Pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	pools.Close()
	if err := pools.Guard.Ping(t.Context()); err == nil {
		t.Fatal("the guard pool is still open")
	}
}
