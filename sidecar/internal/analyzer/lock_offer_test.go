package analyzer

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/backendguard"
)

func TestReviewedLockOfferPinsWaitingChangeInsteadOfReader(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	w := backendguard.LockWitness{Role: "app", RoleID: 123, DatabaseID: 456,
		WaiterPID: 55, WaiterStart: at, WaiterQuery: at, WaitSince: at,
		ReaderPID: 61, ReaderStart: at, Relation: 90, LockSince: at}
	f := Finding{Category: "lock_chain", ObjectIdentifier: "pid:61",
		Detail: map[string]any{"pid": 61, "root_blocker_pid": 61, "root_blocker_state": "active",
			"queued_ddl_pid": 62}}
	signal := lockOffer{pid: 62, app: "deploy", query: "ALTER TABLE t ADD COLUMN n int",
		backend: at, start: at, w: w}
	signal.bind(&f, "cancel")
	got := bindOrdinarySignals("shop", []Finding{f})[0]
	if got.RecommendedSQL != "SELECT pg_cancel_backend(62);" || got.Detail["pid"] != 62 ||
		got.Detail["root_blocker_pid"] != 61 || got.Detail["signal_generation"] == nil ||
		got.ActionRisk != "moderate" {
		t.Fatalf("wrong action %+v", got)
	}
	if pid, op := lockOfferTarget(Finding{Detail: map[string]any{
		"root_blocker_pid": 61, "queued_ddl_pid": 62, "queued_ddl_waiters": 0}}); pid != 0 || op != "" {
		t.Fatalf("a change waiting alone: %d %s", pid, op)
	}
}

func TestQueuedChangeHasPriorityOnlyWhenThereIsARealWaiter(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	idle := backendguard.IdleBlock{StateChange: at, TransactionStart: at,
		WaiterPID: 93, WaiterStart: at}
	f := Finding{Category: "lock_chain", ObjectIdentifier: "pid:78",
		Detail: map[string]any{"root_blocker_pid": 78, "root_blocker_state": "idle in transaction",
			"idle_block": idle, "queued_ddl_pid": 81, "queued_ddl_waiters": 0}}
	if p, op := lockOfferTarget(f); p != 0 || op != "" {
		t.Fatalf("never end an idle reader of a waiting change: %d %s", p, op)
	}
	f.Detail["queued_ddl_waiters"] = 2
	if p, op := lockOfferTarget(f); p != 81 || op != "cancel" {
		t.Fatalf("wrong queued change: %d %s", p, op)
	}
	delete(f.Detail, "queued_ddl_pid")
	delete(f.Detail, "queued_ddl_waiters")
	p, op := lockOfferTarget(f)
	if p != 78 || op != "terminate" {
		t.Fatalf("wrong idle transaction: %d %s", p, op)
	}
	w := backendguard.LockWitness{Role: "app", RoleID: 123, DatabaseID: 456,
		WaiterPID: 93, WaiterStart: at, WaiterQuery: at, WaitSince: at}
	signal := lockOffer{pid: p, start: at, backend: at, app: "editor", query: "SELECT 1", w: w}
	signal.bind(&f, op)
	got := bindOrdinarySignals("shop", []Finding{f})[0]
	if got.RecommendedSQL != "SELECT pg_terminate_backend(78);" || got.ActionRisk != "high" ||
		got.RollbackSQL != "" || got.Detail["signal_generation"] == nil {
		t.Fatalf("wrong review %+v", got)
	}
	signal.w.DatabaseID = 0
	signal.bind(&f, op)
	if got := bindOrdinarySignals("shop", []Finding{f})[0]; got.RecommendedSQL != "" {
		t.Fatalf("bound an incomplete witness: %+v", got)
	}
}
