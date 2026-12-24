package analyzer

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/backendguard"
)

func TestIdleSignalNeedsTheSameTransactionAndDirectWaiter(t *testing.T) {
	one := signalRootForTest()
	one.RootBlockerState = "idle in transaction"
	one.WaiterPID = 88
	one.WaiterStart = one.RootBlockerSince
	one.StateChange = one.RootBlockerSince.Add(time.Second)
	one.TransactionStart = one.RootBlockerSince.Add(-time.Second)
	one.OldestWaitSince = one.StateChange
	one.MaySignal = true
	review := func(c LockChain) Finding {
		return bindOrdinarySignals("shop", []Finding{buildActionableFinding(c, baseLockChainConfig())})[0]
	}
	got := review(one)
	gen, ok := got.Detail[backendguard.GenerationField].(string)
	if !ok || gen == "" || got.ActionRisk != "high" || got.RecommendedSQL == "" {
		t.Fatal(got)
	}
	again := one
	again.StateChange = again.StateChange.Add(time.Second)
	if review(again).Detail[backendguard.GenerationField] == gen {
		t.Fatal("changed transaction accepted")
	}
	for _, mutate := range []func(*LockChain){
		func(c *LockChain) { c.WaiterPID = 0 }, func(c *LockChain) { c.WaiterStart = time.Time{} },
		func(c *LockChain) { c.TransactionStart = time.Time{} }, func(c *LockChain) { c.Protected = true },
		func(c *LockChain) { c.MaySignal = false }, func(c *LockChain) { c.StrongWaitPID = 88 },
	} {
		c := one
		mutate(&c)
		if f := review(c); f.RecommendedSQL != "" || f.Detail[backendguard.GenerationField] != nil {
			t.Fatalf("unsafe target: %+v", f)
		}
	}
}
