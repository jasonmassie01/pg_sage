package analyzer

import (
	"strings"
	"testing"
	"time"
)

// Synthetic counters, disconnected catalog entry, real source and control
// databases. A capture sender replaces only the final transport.
func channelInventory(t *testing.T, r *routeStores, h *signalHistory,
	tick int, enabled bool, count int64) stagedInventory {
	t.Helper()
	s := r.sub
	s.Enabled, s.ApplyErrorCount = enabled, i64(count)
	s.SyncErrorCount, s.SyncTableErrorCount, s.SyncSeqErrorCount = nil, i64(0), i64(0)
	if enabled {
		s.WorkerPID = i32(42)
	}
	return stageInventory(t, h, tick, s)
}

func channelEpisode(t *testing.T, h *signalHistory, severity string) (string, string) {
	t.Helper()
	var id string
	var at time.Time
	const q = `SELECT id::text,created_at FROM sage.findings
        WHERE category='subscription_errors' AND status='open' AND severity=$1`
	if err := h.a.pool.QueryRow(t.Context(), q, severity).Scan(&id, &at); err != nil {
		t.Fatalf("missing open %s finding: %v", severity, err)
	}
	return id, at.UTC().Format(time.RFC3339Nano)
}

// Advance beyond the cooldown without waiting on a wall clock. Do not
// alter the source, delivery stamp, open flag, severity or outbox rows.
func pastChannelCooldown(t *testing.T, r *routeStores) {
	t.Helper()
	mustExec(t, r.control, `UPDATE sage.notification_state
        SET first_sent_at=first_sent_at-interval '1 hour',
            last_sent_at=last_sent_at-interval '1 hour' WHERE database='orders'`)
}

func channelQueue(t *testing.T, r *routeStores, name, severity, status string, want int) {
	t.Helper()
	const q = `SELECT count(*) FROM sage.notification_outbox o
        JOIN sage.notification_channels c ON c.id=o.channel_id
        WHERE c.name=$1 AND o.payload->>'severity'=$2 AND o.status=$3
            AND o.event='finding_opened' AND o.database='orders'`
	var n int
	err := r.control.QueryRow(t.Context(), q, name, severity, status).Scan(&n)
	if err != nil || n != want {
		t.Fatalf("%s %s %s rows=%d, want %d: %v", name, severity, status, n, want, err)
	}
}

func checkChannelPages(t *testing.T, r *routeStores, want int) {
	t.Helper()
	if len(r.sink.calls) != want {
		t.Fatalf("captured %d messages, want %d critical openings", len(r.sink.calls), want)
	}
	for _, e := range r.sink.calls {
		if e.Resolve || e.Severity != "critical" || e.Data["reminder"] == true ||
			e.Type != "finding_opened" || e.Data["category"] != "subscription_errors" {
			t.Fatalf("unexpected page: %+v", e)
		}
	}
}

func TestSubscriptionChannelCancelledOpening(t *testing.T) {
	r := newRouteStores(t)
	h, _ := r.restart(t)
	channelInventory(t, r, h, 1, false, 1).commit(t)
	id, at := channelEpisode(t, h, "critical")
	channelQueue(t, r, "first", "critical", "pending", 1)
	h, d := r.restart(t)
	channelInventory(t, r, h, 2, true, 2).commit(t)
	if current, stamp := channelEpisode(t, h, "warning"); current != id || stamp != at {
		t.Fatal("downgrade changed source generation")
	}
	r.drain(t, d, 0)
	channelQueue(t, r, "first", "critical", "cancelled", 1)
	checkChannelPages(t, r, 0)
	pastChannelCooldown(t, r)
	h, d = r.restart(t)
	channelInventory(t, r, h, 3, false, 2).commit(t)
	if current, stamp := channelEpisode(t, h, "critical"); current != id || stamp != at {
		t.Fatal("expected escalation of the original finding")
	}
	r.drain(t, d, 1)
	channelInventory(t, r, h, 4, false, 2).commit(t)
	r.drain(t, d, 0)
	checkChannelPages(t, r, 1)
	channelQueue(t, r, "first", "critical", "sent", 1)
	checkNoticeCount(t, h, 0)
}

func refuseChannelInsert(t *testing.T, r *routeStores) {
	t.Helper()
	r.channel(t, "second")
	mustExec(t, r.control, `CREATE FUNCTION public.reject_route() RETURNS trigger
        LANGUAGE plpgsql AS $$ BEGIN
        IF EXISTS(SELECT FROM sage.notification_channels
                  WHERE id=NEW.channel_id AND name='second') THEN
            RAISE EXCEPTION 'offline channel';
        END IF;
        RETURN NEW;
        END $$;
        CREATE TRIGGER refusal BEFORE INSERT ON sage.notification_outbox
        FOR EACH ROW EXECUTE FUNCTION public.reject_route()`)
}

func checkChannelRefusal(t *testing.T, v stagedInventory) {
	t.Helper()
	err := v.h.a.finalizeCycle(t.Context(), v.all, v.cats)
	if err == nil || !strings.Contains(err.Error(), "refused on 1") {
		t.Fatalf("expected refusal on one channel, got %v", err)
	}
}

func TestSubscriptionChannelRefusedWarning(t *testing.T) {
	r := newRouteStores(t)
	refuseChannelInsert(t, r)
	h, _ := r.restart(t)
	channelInventory(t, r, h, 1, true, 0).commit(t)
	checkChannelRefusal(t, channelInventory(t, r, h, 2, true, 1))
	channelQueue(t, r, "first", "warning", "pending", 1)
	checkNoticeCount(t, h, 1)
	checkChannelRefusal(t, channelInventory(t, r, h, 3, false, 1))
	h, d := r.restart(t)
	checkChannelRefusal(t, channelInventory(t, r, h, 4, false, 1))
	channelEpisode(t, h, "critical")
	channelQueue(t, r, "first", "critical", "pending", 1)
	channelQueue(t, r, "second", "critical", "pending", 0)
	r.drain(t, d, 1)
	checkChannelPages(t, r, 1)
	mustExec(t, r.control, "DROP TRIGGER refusal ON sage.notification_outbox")
	h, d = r.restart(t)
	channelInventory(t, r, h, 5, false, 1).commit(t)
	channelInventory(t, r, h, 6, false, 1).commit(t)
	r.drain(t, d, 1)
	checkChannelPages(t, r, 2)
	for _, name := range []string{"first", "second"} {
		channelQueue(t, r, name, "warning", "sent", 0)
		channelQueue(t, r, name, "critical", "sent", 1)
	}
	checkNoticeCount(t, h, 0)
}

func TestSubscriptionChannelDisabledRetirement(t *testing.T) {
	r := newRouteStores(t)
	h, d := r.restart(t)
	channelInventory(t, r, h, 1, false, 1).commit(t)
	r.drain(t, d, 1)
	id, at := channelEpisode(t, h, "critical")
	const toggle = `UPDATE sage.notification_channels SET enabled=$1 WHERE name='first'`
	mustExec(t, r.control, toggle, false)
	h.a.eval.disabled = map[string]bool{"subscription_errors": true}
	h.a.eval.disabledBy = "owner"
	h.a.resolveDisabled(t.Context())
	r.drain(t, d, 0)
	checkChannelPages(t, r, 1)
	checkNoticeCount(t, h, 0)
	pastChannelCooldown(t, r)
	mustExec(t, r.control, toggle, true)
	h, d = r.restart(t)
	channelInventory(t, r, h, 2, false, 1).commit(t)
	next, stamp := channelEpisode(t, h, "critical")
	if next == id || stamp == at {
		t.Fatal("expected a distinct source generation after rule reactivation")
	}
	var current bool
	err := r.control.QueryRow(t.Context(), `SELECT open AND payload#>>'{data,finding_id}'=$1
        AND payload#>>'{data,finding_created_at}'=$2
        FROM sage.notification_state WHERE database='orders'`, next, stamp).Scan(&current)
	if err != nil || !current {
		t.Errorf("control state did not switch to the new episode: %v", err)
	}
	r.drain(t, d, 1)
	channelInventory(t, r, h, 3, false, 1).commit(t)
	r.drain(t, d, 0)
	checkChannelPages(t, r, 2)
	channelQueue(t, r, "first", "critical", "sent", 2)
	checkNoticeCount(t, h, 0)
}
