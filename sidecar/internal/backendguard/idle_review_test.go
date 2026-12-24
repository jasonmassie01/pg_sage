package backendguard

import (
	"testing"
	"time"
)

// Session reads and refusal at the side-effect boundary use real PostgreSQL in
// producercontract. The approval binding and wording here are pure.
func TestIdleSignalRequiresBoundTransactionAndWaiter(t *testing.T) {
	t.Parallel()
	const sql = "SELECT pg_terminate_backend(5);"
	base := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	query := base.Add(30 * time.Minute)
	i := IdleBlock{WaiterPID: 8, WaiterStart: base,
		TransactionStart: query.Add(time.Microsecond), StateChange: query.Add(time.Second)}
	w := LockWitness{Role: "web", RoleID: 45, DatabaseID: 900, WaiterPID: 8,
		WaiterStart: base, WaiterQuery: query, WaitSince: query.Add(time.Minute)}
	if !i.Valid(5, base, query) || !w.Valid(5, "terminate") || w.Valid(5, "cancel") ||
		w.Valid(5, "") || w.Valid(8, "terminate") {
		t.Fatal("failed to bind a BEGIN or to separate idle work from a waiting ALTER")
	}
	d := ordinaryEvidence()
	d["root_blocker_state"] = "idle in transaction"
	if g := testGeneration(t, "orders", "lock_chain", sql, d); g != "" {
		t.Fatal("idle termination without transaction evidence")
	}
	d["idle_block"], d["lock_witness"] = i, w
	gen := testGeneration(t, "orders", "lock_chain", sql, d)
	if gen == "" || testGeneration(t, "orders", "runaway_query", sql, d) != "" ||
		testGeneration(t, "orders", "lock_chain", signalCancelTest, d) != "" {
		t.Fatal("expected a lock termination only")
	}
	i.StateChange = i.StateChange.Add(time.Microsecond)
	d["idle_block"] = i
	if next := testGeneration(t, "orders", "lock_chain", sql, d); next == "" || next == gen {
		t.Fatal("new transaction state reused an approval")
	}
	delete(d, "lock_witness")
	if testGeneration(t, "orders", "lock_chain", signalCancelTest, d) != "" {
		t.Fatal("accepted an idle transaction for cancellation")
	}
}

func TestIdleReviewRejectsMissingOrImpossibleTimes(t *testing.T) {
	t.Parallel()
	start := time.Unix(400, 0)
	query := start.Add(time.Minute)
	for _, edit := range []func(*IdleBlock){
		func(v *IdleBlock) { v.WaiterPID = 0 },
		func(v *IdleBlock) { v.WaiterPID = 71 },
		func(v *IdleBlock) { v.WaiterStart = time.Time{} },
		func(v *IdleBlock) { v.TransactionStart = time.Time{} },
		func(v *IdleBlock) { v.TransactionStart = start.Add(-time.Nanosecond) },
		func(v *IdleBlock) { v.StateChange = query.Add(-time.Nanosecond) },
		func(v *IdleBlock) { v.TransactionStart = query.Add(time.Second) },
	} {
		i := IdleBlock{StateChange: query, TransactionStart: start, WaiterPID: 93, WaiterStart: start}
		edit(&i)
		if i.Valid(71, start, query) {
			t.Fatalf("accepted %+v", i)
		}
	}
	if (*IdleBlock)(nil).Valid(71, start, query) || (*LockWitness)(nil).Valid(71, "cancel") {
		t.Fatal("accepted missing evidence")
	}
}

func TestWaitingChangeIdentifiesTheChangeBeforeTheReader(t *testing.T) {
	t.Parallel()
	for n, suffix := range []string{".", ", and 1 session waits behind it.",
		", and 2 sessions wait behind it."} {
		want := "Stop the waiting change first. Process 12 waits for process 34" + suffix
		if got := WaitingChange(12, 34, n); got != want {
			t.Fatalf("waiters %d: %q, want %q", n, got, want)
		}
	}
}
