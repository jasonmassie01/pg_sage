package analyzer

import (
	"strconv"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/testsupport/subfixture"
)

// B starts collection later but reads before A. Stage B's analysis after
// A commits, so both see the current revision and only read times distinguish
// the stale evidence. Reproduce with unchanged and increasing counters.
func TestSubscriptionRouteReadOrder(t *testing.T) {
	for _, total := range []int64{5, 6} {
		t.Run(strconv.FormatInt(total, 10), func(t *testing.T) {
			h := newInventoryHistory(t)
			old := signalSub(t, "orders", 31, 5)
			old.ReadAt = timePtr(subT0)
			stageInventory(t, h, 0, old).commit(t)
			fresh := signalSub(t, "orders", 31, total)
			fresh.Enabled, fresh.WorkerPID = false, nil
			fresh.ReadAt = timePtr(subT0.Add(5 * time.Second))
			stageInventory(t, h, 1, fresh).commit(t)
			before := latestInventoryEvidence(t, h, 31, int(total))
			if h.d.count() != 1 || h.d.events[0].Severity != "critical" {
				t.Fatalf("disabled subscription was never reported: %+v", h.d.events)
			}
			b := inventoryWriter(h.a.pool, 500)
			old.ReadAt = timePtr(subT0.Add(3 * time.Second))
			stageInventory(t, b, 2, old).stale(t)
			if after := latestInventoryEvidence(t, h, 31, int(total)); after != before {
				t.Fatal("early reading rewrote newer evidence")
			}
			fresh.Enabled, fresh.WorkerPID = true, i32(42)
			fresh.ReadAt = timePtr(subT0.Add(8 * time.Second))
			stageInventory(t, h, 7, fresh).commit(t)
			if h.d.count() != 2 || !h.d.events[1].Resolve {
				t.Fatalf("fresh recovery did not close: %+v", h.d.events)
			}
		})
	}
}

func TestSubscriptionRouteDisableWarning(t *testing.T) {
	h := newInventoryHistory(t)
	sub := signalSub(t, "orders", 32, 0)
	sub.LatestEndTime = timePtr(subT0.Add(-2 * time.Hour))
	stageInventory(t, h, 1, sub).commit(t)
	if h.d.count() != 1 || h.d.events[0].Severity != "warning" {
		t.Fatalf("missing initial lag alert: %+v", h.d.events)
	}
	h.a.eval.disabled = map[string]bool{"subscription_lag": true}
	h.a.eval.disabledBy = "owner"
	h.a.resolveDisabled(t.Context())
	h.a.resolveDisabled(t.Context())
	if h.d.count() != 2 || !h.d.events[1].Resolve ||
		h.d.events[1].Data["resolution"] != "identity_retired" ||
		h.d.events[1].DedupKey != h.d.events[0].DedupKey {
		t.Fatalf("missing a single neutral closure: %+v", h.d.events)
	}
	stageInventory(t, h, 2, sub).commit(t)
	if h.d.count() != 3 || h.d.events[2].Resolve ||
		h.d.events[0].Data["finding_id"] == h.d.events[2].Data["finding_id"] {
		t.Fatalf("expected a new episode on re-enable: %+v", h.d.events)
	}
	checkNoticeCount(t, h, 0)
}

// Commit both outboxes. Recreate the dispatcher before its first delivery,
// without a new analysis. Use a real, database-local statistics reset.
func TestSubscriptionRouteResetAfterSchedule(t *testing.T) {
	r := newRouteStores(t)
	subfixture.PrimeSubscriptionReset(t, r.source.a.pool, r.sub.OID)
	h, _ := r.restart(t)
	var major int
	var read time.Time
	ctx := t.Context()
	const clock = "SELECT current_setting('server_version_num')::int/10000,clock_timestamp()"
	if err := h.a.pool.QueryRow(ctx, clock).Scan(&major, &read); err != nil {
		t.Fatal(err)
	}
	if major < 15 {
		var absent bool
		const noStats = "SELECT to_regclass('pg_catalog.pg_stat_subscription_stats') IS NULL"
		if err := h.a.pool.QueryRow(ctx, noStats).Scan(&absent); err != nil || !absent {
			t.Fatalf("PG14 counter capability = %v, err %v", !absent, err)
		}
		return
	}
	r.sub.ReadAt = &read
	stageInventory(t, h, 1, r.sub).commit(t)
	checkNoticeCount(t, h, 0)
	var pending int
	const queued = "SELECT count(*) FROM sage.notification_outbox WHERE status='pending'"
	if err := r.control.QueryRow(ctx, queued).Scan(&pending); err != nil || pending != 1 {
		t.Fatalf("expected one control outbox entry, got %d, err %v", pending, err)
	}
	mustExec(t, h.a.pool, "SELECT pg_catalog.pg_stat_reset_subscription_stats($1)", r.sub.OID)
	var reset time.Time
	const stats = "SELECT stats_reset FROM pg_catalog.pg_stat_subscription_stats WHERE subid=$1"
	if err := h.a.pool.QueryRow(ctx, stats, r.sub.OID).Scan(&reset); err != nil || !reset.After(read) {
		t.Fatalf("expected a fresh reset after %v, got %v, err %v", read, reset, err)
	}
	_, d := r.restart(t)
	requireHeldReading(t, r, d)
	if len(r.sink.calls) != 0 {
		t.Fatal("opening arrived after its counters reset")
	}
}
