package analyzer

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/notify"
)

// Keep the second channel unavailable from the retirement of A through
// the next opening B. Its owed close must stay ahead of B on that route
// without blocking a channel that already accepted A's close.
func TestSubscriptionChannelRefusedClose(t *testing.T) {
	r := newRouteStores(t)
	refuseChannelInsert(t, r)
	mustExec(t, r.control, "ALTER TABLE sage.notification_outbox DISABLE TRIGGER refusal")
	h, d := r.restart(t)
	channelInventory(t, r, h, 1, false, 1).commit(t)
	r.drain(t, d, 2)
	checkChannelPages(t, r, 2)
	id, _ := channelEpisode(t, h, "critical")
	mustExec(t, r.control, "ALTER TABLE sage.notification_outbox ENABLE TRIGGER refusal")
	h.a.eval.disabled = map[string]bool{"subscription_errors": true}
	h.a.eval.disabledBy = "owner"
	h.a.resolveDisabled(t.Context())
	checkNoticeCount(t, h, 1)
	r.drain(t, d, 1)
	checkChannelRetirement(t, r, 2)
	pastChannelCooldown(t, r)
	h, d = r.restart(t)
	checkChannelRefusal(t, channelInventory(t, r, h, 2, false, 1))
	if next, _ := channelEpisode(t, h, "critical"); next == id {
		t.Fatal("the rule did not reopen on a new finding")
	}
	checkChannelRefusal(t, channelInventory(t, r, h, 3, false, 1))
	r.drain(t, d, 1)
	checkChannelReopened(t, r, 3)
	channelQueue(t, r, "first", "critical", "sent", 2)
	channelQueue(t, r, "second", "critical", "sent", 1)
	mustExec(t, r.control, "DROP TRIGGER refusal ON sage.notification_outbox")
	h, d = r.restart(t)
	channelInventory(t, r, h, 4, false, 1).commit(t)
	r.drain(t, d, 1)
	checkChannelRetirement(t, r, 4)
	channelInventory(t, r, h, 5, false, 1).commit(t)
	r.drain(t, d, 1)
	checkChannelReopened(t, r, 5)
	checkNoticeCount(t, h, 0)
	for _, name := range []string{"first", "second"} {
		channelQueue(t, r, name, "critical", "sent", 2)
	}
}

func checkChannelRetirement(t *testing.T, r *routeStores, index int) {
	t.Helper()
	if len(r.sink.calls) != index+1 {
		t.Fatalf("expected exactly %d messages, got %d", index+1, len(r.sink.calls))
	}
	e := r.sink.calls[index]
	if !e.Resolve || e.Data["resolution"] != notify.IdentityRetired ||
		e.DedupKey != r.sink.calls[0].DedupKey {
		t.Fatalf("expected one neutral retirement on the opening key, got %+v", e)
	}
}

func checkChannelReopened(t *testing.T, r *routeStores, index int) {
	t.Helper()
	if len(r.sink.calls) != index+1 {
		t.Fatalf("expected exactly %d messages, got %d", index+1, len(r.sink.calls))
	}
	e := r.sink.calls[index]
	if e.Resolve || e.Severity != "critical" || e.Data["reminder"] == true ||
		e.DedupKey != r.sink.calls[0].DedupKey {
		t.Fatalf("expected a fresh critical opening on the original key, got %+v", e)
	}
}
