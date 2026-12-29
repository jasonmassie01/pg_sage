package analyzer

import (
	"context"
	"testing"
)

// A new publisher gets one chance to use the already committed observation.
// Verify both lost evidence and cancellation without waiting for a poll.
func TestSubscriptionRouteAliasActivation(t *testing.T) {
	for _, mode := range []string{"current", "missing_counter", "stale_cycle", "stopped"} {
		t.Run(mode, func(t *testing.T) {
			old := newInventoryHistory(t).a.pool
			r := newRouteStores(t)
			h, d := r.restart(t)
			d.BindSubscriptionFindings(t.Context(), "orders", old)
			stageInventory(t, h, 1, r.sub).commit(t)
			r.checkUnpublishedNotice(t, d, 0, false)
			switch mode {
			case "missing_counter":
				s := r.sub
				s.ApplyErrorCount = nil
				stageInventory(t, h, 2, s).commit(t)
			case "stale_cycle":
				err := h.a.holdSubscriptionCycle(t.Context(), errStaleSnapshot)
				if err == nil || err.Error() != errStaleSnapshot.Error() {
					t.Fatalf("hold previous observation: %v", err)
				}
			}
			d.BindSubscriptionFindings(t.Context(), "orders", h.a.pool)
			if mode == "stopped" {
				ctx, cancel := context.WithCancel(t.Context())
				h.a.cycleMu.Lock()
				cancel()
				h.a.ResumeSubscriptionNotices(ctx)
				h.a.cycleMu.Unlock()
				r.checkUnpublishedNotice(t, d, 0, false)
			}
			h.a.ResumeSubscriptionNotices(t.Context())
			if mode == "missing_counter" || mode == "stale_cycle" {
				r.checkUnpublishedNotice(t, d, 0, false)
				stageInventory(t, h, 3, r.sub).commit(t)
			}
			r.drain(t, d, 1)
			h.a.ResumeSubscriptionNotices(t.Context())
			r.drain(t, d, 0)
			checkNoticeCount(t, h, 0)
			if len(r.sink.calls) != 1 || r.sink.calls[0].Resolve {
				t.Fatal("expected exactly one opening from current evidence")
			}
		})
	}
}
