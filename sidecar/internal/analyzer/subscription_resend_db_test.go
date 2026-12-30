package analyzer

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/testsupport/subfixture"
)

// A channel already paged for the open episode keeps that decision after
// a statistics reset. Only a held delivery needs the new observation.
func TestSubscriptionRouteFreshCountersPreserveReceipts(t *testing.T) {
	r := newRouteStores(t)
	subfixture.PrimeSubscriptionReset(t, r.source.a.pool, r.sub.OID)
	r.channel(t, "second")
	h, d := r.restart(t)
	var major int
	const version = "SELECT current_setting('server_version_num')::int/10000"
	if err := h.a.pool.QueryRow(t.Context(), version).Scan(&major); err != nil {
		t.Fatal(err)
	}
	if major < 15 {
		if major != 14 {
			t.Fatalf("unexpected major %d", major)
		}
		return // No subscription error counters before PG15.
	}
	r.sub.ReadAt = readRouteAt(t, h)
	stageInventory(t, h, 1, r.sub).commit(t)
	mustExec(t, r.control, `UPDATE sage.notification_outbox
		SET next_attempt_at=now()+interval '1 hour'
		WHERE channel_id=(SELECT id FROM sage.notification_channels WHERE name='second')`)
	r.drain(t, d, 1)
	mustExec(t, h.a.pool, "SELECT pg_catalog.pg_stat_reset_subscription_stats($1)", r.sub.OID)
	requireHeldReading(t, r, d)
	var reset time.Time
	const stamp = "SELECT stats_reset FROM pg_catalog.pg_stat_subscription_stats WHERE subid=$1"
	err := h.a.pool.QueryRow(t.Context(), stamp, r.sub.OID).Scan(&reset)
	if err != nil || !reset.After(*r.sub.ReadAt) {
		t.Fatalf("reset = %v, read = %v, err = %v", reset, r.sub.ReadAt, err)
	}
	r.sub.StatsReset = &reset
	for tick := 2; tick <= 3; tick++ {
		h, d = r.restart(t)
		r.sub.ReadAt = readRouteAt(t, h)
		stageInventory(t, h, tick, r.sub).commit(t)
		mustExec(t, r.control, `UPDATE sage.notification_outbox SET next_attempt_at=now()
			WHERE status='pending'`)
		r.drain(t, d, 3-tick)
	}
	for _, name := range []string{"first", "second"} {
		channelQueue(t, r, name, "critical", "sent", 1)
	}
}
