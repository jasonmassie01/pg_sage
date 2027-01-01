package analyzer

import (
	"context"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/notify"
)

// A has a partial delivery. B stays pending and C finishes. Neither
// replacement can consume the other original channel's opening.
func TestSubscriptionRouteReturnChain(t *testing.T) {
	for _, kind := range []string{"memory", "postgres"} {
		t.Run(kind, func(t *testing.T) {
			r := newRouteStores(t)
			var store notify.Store = notify.NewPoolStore(r.control, nil)
			if kind == "memory" {
				store = notify.NewMemoryStore()
				r.addReturnRoute(t, store, "first")
			}
			r.addReturnRoute(t, store, "second")
			sink := &returnCapture{routeRecorder: r.sink}
			d := sink.worker(store)
			r.observeAlias(t, d, r.source, 1, "orders")
			prior := recordReturnDelivery(t, store, 1)
			r.observeAlias(t, d, newInventoryHistory(t), 1, "backup")
			r.addReturnRoute(t, store, "third")
			r.observeAlias(t, d, newInventoryHistory(t), 1, "other")
			recordReturnDelivery(t, store, 3)

			d = sink.worker(store)
			r.observeAlias(t, d, r.source, 2, "orders")
			r.drain(t, d, 1)
			checkChannelPages(t, r, 1)
			if prior == sink.name || sink.name != "first" && sink.name != "second" {
				t.Fatalf("prior route %q, recovered %q", prior, sink.name)
			}
			r.observeAlias(t, d, newInventoryHistory(t), 1, "reserve")
			recordReturnDelivery(t, store, 3)
			d = sink.worker(store)
			r.observeAlias(t, d, r.source, 3, "orders")
			r.drain(t, d, 0)
			checkChannelPages(t, r, 1)
		})
	}
}

type returnCapture struct {
	*routeRecorder
	name string
}

func (s *returnCapture) worker(store notify.Store) *notify.Dispatcher {
	d := notify.NewDispatcherWithStore(store, noopLog)
	d.RegisterSender(s)
	d.UseOutbox(store)
	return d
}

func (s *returnCapture) Send(ctx context.Context, ch notify.Channel, e notify.Event) error {
	s.mu.Lock()
	s.name = ch.Name
	s.mu.Unlock()
	return s.routeRecorder.Send(ctx, ch, e)
}

func (r *routeStores) addReturnRoute(t *testing.T, store notify.Store, name string) {
	t.Helper()
	if m, ok := store.(*notify.MemoryStore); ok {
		id := m.AddChannel(notify.Channel{Name: name, Type: "teams", Enabled: true})
		m.AddRule(notify.Rule{ChannelID: id, Event: "finding_opened", Enabled: true, MinSeverity: "info"})
		return
	}
	r.channel(t, name)
}

func (r *routeStores) observeAlias(t *testing.T, d *notify.Dispatcher, h *signalHistory,
	tick int, name string) {
	t.Helper()
	h.a.WithDispatcher(d)
	d.BindSubscriptionFindings(t.Context(), "orders", h.a.pool)
	s := r.sub
	s.Name = name
	stageInventory(t, h, tick, s).commit(t)
	checkNoticeCount(t, h, 0)
}

// Model prior acknowledged deliveries only. The final return exercises a
// real worker reading A's disconnected local subscription and captured sink.
func recordReturnDelivery(t *testing.T, store notify.Store, n int) string {
	t.Helper()
	now := time.Now()
	rows, err := store.ClaimDue(t.Context(), now, n)
	if err != nil || len(rows) != n {
		t.Fatalf("claim history: %d openings, want %d: %v", len(rows), n, err)
	}
	var name string
	for _, row := range rows {
		ch, err := store.Channel(t.Context(), row.ChannelID)
		if err != nil || ch == nil || row.Event != "finding_opened" {
			t.Fatalf("historical channel %d, event %q: %v", row.ChannelID, row.Event, err)
		}
		name = ch.Name
		out := notify.AttemptOutcome{Status: "sent", Attempts: 1, NextAttemptAt: now}
		if err := store.FinishAttempt(t.Context(), row.ID, out); err != nil {
			t.Fatal(err)
		}
	}
	return name
}
