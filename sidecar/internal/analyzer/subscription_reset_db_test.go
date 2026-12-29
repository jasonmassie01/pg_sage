package analyzer

import (
	"testing"
	"time"
)

// The first zero after a reset says nothing about errors erased by the reset.
// Drive consecutive writers through the same persisted subscriber inventory.
func TestSubscriptionRouteZeroAfterReset(t *testing.T) {
	h := newInventoryHistory(t)
	old := signalSub(t, "orders", 31, 0)
	stageInventory(t, h, 0, old).commit(t)
	fault := signalSub(t, "orders", 31, 1)
	stageInventory(t, h, 1, fault).commit(t)
	if h.d.count() != 1 || h.d.events[0].Severity != "warning" {
		t.Fatalf("missing opening warning: %+v", h.d.events)
	}
	old.StatsReset = timePtr(subT0.Add(1500 * time.Millisecond))
	old.WorkerPID = nil
	stageInventory(t, h, 2, old).commit(t)
	if h.d.count() != 1 {
		t.Errorf("zero after a reset announced recovery: %+v", h.d.events)
	}
	old.WorkerPID = i32(42)
	stageInventory(t, h, 3, old).commit(t)
	if h.d.count() != 2 || !h.d.events[1].Resolve ||
		h.d.events[1].DedupKey != h.d.events[0].DedupKey {
		t.Errorf("steady new epoch never closed: %+v", h.d.events)
	}
}

// No observation timestamp was supplied by the empty collector. Its
// later start cannot prove absence after a stamped non-empty reading.
func TestSubscriptionRouteNoClockOnEmpty(t *testing.T) {
	h := newInventoryHistory(t)
	w := inventoryWriter(h.a.pool, 500)
	old := signalSub(t, "orders", 31, 0)
	old.ReadAt = timePtr(subT0.Add(5 * time.Second))
	stageInventory(t, h, 1, old).commit(t)
	stageInventory(t, w, 2).stale(t)
	var n int
	const sql = `SELECT count(*) FROM sage.subscription_observation
        WHERE subscription_oid=31 AND apply_count=0`
	if err := h.a.pool.QueryRow(t.Context(), sql).Scan(&n); err != nil || n != 1 {
		t.Errorf("empty inventory discarded the later baseline: %d, %v", n, err)
	}
	fault := signalSub(t, "orders", 31, 1)
	fault.ReadAt = timePtr(subT0.Add(8 * time.Second))
	stageInventory(t, h, 7, fault).commit(t)
	if h.d.count() != 1 || h.d.events[0].Severity != "warning" {
		t.Fatalf("lost the first error after delayed absence: %+v", h.d.events)
	}
}
