package analyzer

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
)

// Row locks in this test's database leave unrelated finding inserts free.
// Bound wall time independently of the configured application timeout.
func TestSignalInventoryBlockedWrites(t *testing.T) {
	for _, phase := range []string{"unchanged errors", "withdrawal", "closure", "lag refresh"} {
		t.Run(phase, func(t *testing.T) {
			h := newInventoryHistory(t)
			var subs []collector.SubscriptionInfo
			for oid := uint32(61); oid <= 68; oid++ {
				s := signalCritical(t, oid)
				s.Name = fmt.Sprintf("orders_%d", oid)
				if phase == "lag refresh" {
					s.Enabled, s.WorkerPID = true, i32(101)
					s.LastMsgReceiptTime = timePtr(subT0.Add(-15 * time.Minute))
				}
				subs = append(subs, s)
			}
			stageInventory(t, h, 1, subs...).commit(t)
			if h.d.count() != len(subs) {
				t.Fatalf("expected one active alert per OID, got %+v", h.d.events)
			}
			writer := inventoryWriter(h.a.pool, 120)
			switch phase {
			case "withdrawal":
				for i := range subs {
					subs[i].ApplyErrorCount = nil
				}
			case "closure":
				subs = nil
			}
			blockInventoryRows(t, stageInventory(t, writer, 2, subs...), phase)
			stageInventory(t, h, 3, subs...).commit(t)
			checkAfterInventoryLock(t, h, phase)
		})
	}
}

func blockInventoryRows(t *testing.T, v stagedInventory, phase string) {
	t.Helper()
	ctx, a := context.Background(), v.h.a
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tx.Rollback(ctx); err != nil {
			t.Error(err)
		}
	}()
	tag, err := tx.Exec(ctx, `SELECT id FROM sage.findings WHERE status='open'
	    AND category IN ('subscription_errors','subscription_lag') FOR UPDATE NOWAIT`)
	if err != nil || tag.RowsAffected() != 8 {
		t.Fatalf("failed to lock the eight test rows: %d %v", tag.RowsAffected(), err)
	}
	v.all = append(v.all, Finding{Category: "budget_control", ObjectIdentifier: phase,
		ObjectType: "database", Severity: "info", Title: "Independent finding"})
	guard, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	start := time.Now()
	err = a.finalizeCycle(guard, v.all, v.cats)
	elapsed := time.Since(start)
	if guard.Err() != nil || elapsed > 500*time.Millisecond || err == nil ||
		!strings.Contains(err.Error(), "subscription") {
		t.Errorf("%s escaped or hid a 120ms cumulative budget: %v %v", phase, elapsed, err)
	}
	if countFindingRows(t, a.pool, "budget_control", phase, "open") != 1 {
		t.Error("the blocked update prevented an unrelated save")
	}
	if v.h.d.count() != 1 || v.h.d.events[0].Data["category"] != "budget_control" {
		t.Errorf("unrelated page lost or false closure: %+v", v.h.d.events)
	}
}

func checkAfterInventoryLock(t *testing.T, h *signalHistory, phase string) {
	t.Helper()
	wantStatus, count, pages, pending := "open", 2, 8, false
	if phase == "withdrawal" {
		count, pending = 1, true
	} else if phase == "closure" {
		wantStatus, count, pages = "resolved", 1, 16
	}
	var n int
	err := h.a.pool.QueryRow(context.Background(), `SELECT count(*) FROM sage.findings
	    WHERE category IN ('subscription_errors','subscription_lag')
	    AND status=$1 AND occurrence_count=$2
	    AND COALESCE((detail->>'evidence_pending')::bool,false)=$3`,
		wantStatus, count, pending).Scan(&n)
	if err != nil || n != 8 || h.d.count() != pages {
		t.Errorf("%s did not retry correctly: rows=%d pages=%d err=%v",
			phase, n, h.d.count(), err)
	}
}
