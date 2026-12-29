package analyzer

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/notify"
)

// A is the real disconnected catalog subscriber, with unchanged positive
// counters throughout. B models the colliding cluster on a second source
// database. Keep the two finding histories intact across both switches.
func TestSubscriptionRouteFailback(t *testing.T) {
	for _, mode := range []string{"installed", "prepared", "held", "same_source"} {
		t.Run(mode, func(t *testing.T) {
			r := newRouteStores(t)
			a, d := r.restart(t)
			stageInventory(t, a, 1, r.sub).commit(t)
			checkNoticeCount(t, a, 0)
			stamp := aliasFindingStamp(t, a, subscriptionKey(r.sub))
			if mode == "same_source" {
				r.drain(t, d, 1)
			} else {
				r.switchToBackup(t, a, d, stamp, mode == "held")
			}
			returned := inventoryWriter(a.a.pool, 500)
			returned.a.WithDispatcher(d)
			if mode != "prepared" {
				d.BindSubscriptionFindings(t.Context(), "orders", returned.a.pool)
			}
			observed := r.sub
			if mode == "held" {
				observed.ApplyErrorCount = nil
			}
			stageInventory(t, returned, 2, observed).commit(t)
			if mode == "prepared" {
				r.drain(t, d, 0)
				d.BindSubscriptionFindings(t.Context(), "orders", returned.a.pool)
				returned.a.ResumeSubscriptionNotices(t.Context())
			}
			if mode == "held" {
				r.drain(t, d, 0)
				stageInventory(t, returned, 3, r.sub).commit(t)
			}
			want := 1
			if mode == "same_source" {
				want = 0
			}
			r.drain(t, d, want)
			r.checkFailback(t, returned, d, stamp)
		})
	}
}

func (r *routeStores) switchToBackup(t *testing.T, a *signalHistory, d *notify.Dispatcher,
	stamp string, backoff bool) {
	t.Helper()
	if backoff {
		mustExec(t, a.a.pool, `UPDATE sage.findings SET
            detail=detail||'{"evidence_pending":true}'::jsonb WHERE object_identifier=$1`,
			subscriptionKey(r.sub))
		got, err := d.DrainOutbox(t.Context())
		if err != nil || got != (notify.DrainResult{Retried: 1}) || len(r.sink.calls) != 0 {
			t.Fatalf("first opening must still be waiting: %+v %v", got, err)
		}
	}
	b := newInventoryHistory(t)
	b.a.WithDispatcher(d)
	d.BindSubscriptionFindings(t.Context(), "orders", b.a.pool)
	other := r.sub
	other.Name = "backup"
	stageInventory(t, b, 1, other).commit(t)
	checkNoticeCount(t, b, 0)
	r.savePriorDelivery(t)
	r.checkAliasHistory(t, "pending", stamp, aliasFindingStamp(t, b, subscriptionKey(other)))
	if len(r.sink.calls) != 0 {
		t.Fatal("A must never have reached the sink")
	}
}

func (r *routeStores) checkFailback(t *testing.T, h *signalHistory, d *notify.Dispatcher,
	stamp string) {
	t.Helper()
	if aliasFindingStamp(t, h, subscriptionKey(r.sub)) != stamp {
		t.Fatal("the continuing finding was replaced")
	}
	checkNoticeCount(t, h, 0)
	stageInventory(t, h, 4, r.sub).commit(t)
	r.drain(t, d, 0)
	if len(r.sink.calls) != 1 || r.sink.calls[0].Resolve || r.sink.calls[0].Severity != "critical" {
		t.Fatalf("wanted one opening from A, got %+v", r.sink.calls)
	}
	again, worker := r.restart(t)
	stageInventory(t, again, 5, r.sub).commit(t)
	r.drain(t, worker, 0)
	stageInventory(t, again, 6).commit(t)
	r.drain(t, worker, 1)
	if len(r.sink.calls) != 2 || !r.sink.calls[1].Resolve ||
		r.sink.calls[1].Data["finding_created_at"] != stamp {
		t.Fatalf("wanted the original A episode to close once: %+v", r.sink.calls)
	}
}
