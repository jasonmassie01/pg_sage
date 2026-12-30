package analyzer

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/collector"
	"github.com/pg-sage/sidecar/internal/notify"
	"github.com/pg-sage/sidecar/internal/testsupport/subfixture"
)

// A real disconnected subscription, two databases and the source and control
// outboxes. Supply the two counter samples. Only the reset is performed live.
func readRouteAt(t *testing.T, h *signalHistory) *time.Time {
	t.Helper()
	var now time.Time
	if err := h.a.pool.QueryRow(t.Context(), "SELECT clock_timestamp()").Scan(&now); err != nil {
		t.Fatal(err)
	}
	return &now
}

func TestSubscriptionRouteFreshCriticalAfterReset(t *testing.T) {
	r := newRouteStores(t)
	subfixture.PrimeSubscriptionReset(t, r.source.a.pool, r.sub.OID)
	h, _ := r.restart(t)
	var available, hasStats bool
	const version = `SELECT current_setting('server_version_num')::int >= 150000,
		to_regclass('pg_catalog.pg_stat_subscription_stats') IS NOT NULL`
	err := h.a.pool.QueryRow(t.Context(), version).Scan(&available, &hasStats)
	if err != nil || available != hasStats {
		t.Fatalf("version check = %v, statistics = %v, error = %v", available, hasStats, err)
	}
	if !available {
		return // PG14. The OID and inventory checks still run in the missing catalog case.
	}
	r.sub.ReadAt = readRouteAt(t, h)
	stageInventory(t, h, 1, r.sub).commit(t)
	mustExec(t, h.a.pool, "SELECT pg_catalog.pg_stat_reset_subscription_stats($1)", r.sub.OID)
	const read = "SELECT stats_reset FROM pg_catalog.pg_stat_subscription_stats WHERE subid=$1"
	err = h.a.pool.QueryRow(t.Context(), read, r.sub.OID).Scan(&r.sub.StatsReset)
	if err != nil || r.sub.StatsReset == nil || !r.sub.StatsReset.After(*r.sub.ReadAt) {
		t.Fatalf("reset = %v, first read = %v, error = %v", r.sub.StatsReset, r.sub.ReadAt, err)
	}
	h, d := r.restart(t)
	requireHeldReading(t, r, d)
	zero := r.sub
	zero.ReadAt, zero.ApplyErrorCount = readRouteAt(t, h), i64(0)
	stageInventory(t, h, 2, zero).commit(t)
	requireHeldReading(t, r, d)
	if len(r.sink.calls) != 0 {
		t.Fatalf("reset delivered stale evidence: %+v", r.sink.calls)
	}
	requireOneFreshPage(t, r)
}

func requireOneFreshPage(t *testing.T, r *routeStores) {
	t.Helper()
	for tick := 4; tick <= 5; tick++ {
		h, d := r.restart(t)
		r.sub.ReadAt = readRouteAt(t, h)
		stageInventory(t, h, tick, r.sub).commit(t)
		latestInventoryEvidence(t, h, r.sub.OID, 1)
		mustExec(t, r.control, `UPDATE sage.notification_outbox SET next_attempt_at=now()
			WHERE status='pending'`)
		r.drain(t, d, 5-tick)
		checkNoticeCount(t, h, 0)
	}
	calls := r.sink.calls
	if len(calls) != 1 || calls[0].Resolve || calls[0].Severity != "critical" {
		t.Fatalf("new evidence did not deliver one critical page: %+v", calls)
	}
}

func failCatalogRead(t *testing.T, h *signalHistory, tick int) {
	t.Helper()
	cur := &collector.Snapshot{
		CollectedAt: subT0.Add(time.Duration(tick) * time.Second),
		Unavailable: map[string]string{"subscriptions": "catalog read timed out"},
	}
	if !h.a.claimFreshSnapshot(cur) {
		t.Fatal("failed catalog fixture did not advance the snapshot")
	}
	h.a.eval = newCycleEval()
	h.a.loadCycleInputs(t.Context(), cur)
	h.a.runSnapshotRules(cur, h.prev, false)
	if err := h.a.finalizeCycle(t.Context(), nil, h.a.eval.resolvable(nil)); err != nil {
		t.Errorf("unavailable catalog became a conflicting writer: %v", err)
	}
	h.prev = cur
}

func TestSubscriptionRouteCatalogGapAfterReading(t *testing.T) {
	r := newRouteStores(t)
	h, _ := r.restart(t)
	r.sub.ReadAt = readRouteAt(t, h)
	stageInventory(t, h, 1, r.sub).commit(t)
	latestInventoryEvidence(t, h, r.sub.OID, 1)
	for tick := 2; tick <= 3; tick++ {
		h, d := r.restart(t)
		failCatalogRead(t, h, tick)
		var ok bool
		const held = `SELECT EXISTS (
			SELECT FROM sage.findings f
			JOIN sage.subscription_observation o ON o.subscription_oid=$1
			CROSS JOIN sage.subscription_inventory i
			WHERE f.status='open' AND f.category='subscription_errors'
			  AND f.detail->>'evidence_pending'='true' AND NOT f.detail ? 'manual_sql'
			  AND o.apply_count=1 AND i.read_at=$2)`
		err := h.a.pool.QueryRow(t.Context(), held, r.sub.OID, r.sub.ReadAt).Scan(&ok)
		if err != nil || !ok {
			t.Errorf("catalog gap %d failed to hold advice and preserve baseline: %v", tick, err)
		}
		requireHeldReading(t, r, d)
	}
	requireOneFreshPage(t, r)
}

// A held reading has no transport attempt. A timer retry is expected while
// the original opening is waiting for fresh subscriber evidence.
func requireHeldReading(t *testing.T, r *routeStores, d *notify.Dispatcher) {
	t.Helper()
	before := len(r.sink.calls)
	mustExec(t, r.control, `UPDATE sage.notification_outbox SET next_attempt_at=now()
		WHERE status='pending'`)
	got, err := d.DrainOutbox(t.Context())
	if err != nil || got.Retried != 1 || got.Sent+got.Cancelled+got.Failed != 0 ||
		len(r.sink.calls) != before {
		t.Fatalf("wanted exactly one held delivery, got %+v error %v", got, err)
	}
	var pending int
	const check = `SELECT count(*) FROM sage.notification_outbox
		WHERE status='pending' AND attempts=0 AND last_error<>'' AND next_attempt_at>now()`
	err = r.control.QueryRow(t.Context(), check).Scan(&pending)
	if err != nil || pending != 1 {
		t.Fatalf("unexpected held deliveries with no send attempts: %d, %v", pending, err)
	}
}
