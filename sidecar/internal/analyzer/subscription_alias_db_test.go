package analyzer

import (
	"testing"

	"github.com/pg-sage/sidecar/internal/notify"
)

// The active and prepared generations can share a name but point to
// different subscriber databases. Commit B's inventory before publication,
// then give A's worker a complete opportunity to consume any leaked notice.
func TestSubscriptionRouteAliasHandoff(t *testing.T) {
	for _, mode := range []string{"accepted", "rejected", "retirement"} {
		t.Run(mode, func(t *testing.T) {
			active := newInventoryHistory(t).a.pool
			r := newRouteStores(t)
			h, d := r.restart(t)
			prior := 0
			closing := mode == "retirement"
			if closing {
				stageInventory(t, h, 1, r.sub).commit(t)
				r.drain(t, d, 1)
				prior = 1
			}
			d.BindSubscriptionFindings(t.Context(), "orders", active)
			review := func(tick int) {
				if closing {
					stageInventory(t, h, tick).commit(t)
				} else {
					stageInventory(t, h, tick, r.sub).commit(t)
				}
			}
			review(2)
			r.checkUnpublishedNotice(t, d, prior, closing)
			if mode == "rejected" {
				review(3)
				r.checkUnpublishedNotice(t, d, prior, closing)
				return
			}
			d.BindSubscriptionFindings(t.Context(), "orders", h.a.pool)
			review(3)
			r.drain(t, d, 1)
			checkNoticeCount(t, h, 0)
			review(4)
			r.drain(t, d, 0)
			if len(r.sink.calls) != prior+1 || r.sink.calls[prior].Resolve != closing {
				t.Fatalf("wanted one matching transition after publication: %+v", r.sink.calls)
			}
		})
	}
}

func (r *routeStores) checkUnpublishedNotice(t *testing.T, d *notify.Dispatcher,
	prior int, closing bool) {
	t.Helper()
	const q = `SELECT count(*), count(*) FILTER(WHERE attempt=0 AND closing=$2)
        FROM sage.subscription_notice WHERE database_name=$1`
	var total, waiting, queued int
	err := r.source.a.pool.QueryRow(t.Context(), q, "orders", closing).Scan(&total, &waiting)
	if err != nil || total != 1 || waiting != 1 {
		t.Errorf("prepared source must retain one untouched notice: %d/%d %v", waiting, total, err)
	}
	const count = `SELECT count(*) FROM sage.notification_outbox`
	if err := r.control.QueryRow(t.Context(), count).Scan(&queued); err != nil || queued != prior {
		t.Errorf("shared queue has %d rows before publication, want %d: %v", queued, prior, err)
	}
	result, err := d.DrainOutbox(t.Context())
	if err != nil || result != (notify.DrainResult{}) || len(r.sink.calls) != prior {
		t.Errorf("serving worker consumed a foreign transition: %+v %v", result, err)
	}
}
