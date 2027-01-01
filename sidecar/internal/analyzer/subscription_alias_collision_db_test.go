package analyzer

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/notify"
)

// pg_subscription is cluster-wide. Model the prior cluster's numeric OID
// with a recorded observation on a separate source database. The replacement
// uses its actual disconnected catalog entry and the ordinary delivery check.
func TestSubscriptionRouteAliasCollision(t *testing.T) {
	for _, prior := range []string{"sent", "pending"} {
		t.Run(prior, func(t *testing.T) {
			r := newRouteStores(t)
			old := newInventoryHistory(t)
			h, d := r.restart(t)
			d.BindSubscriptionFindings(t.Context(), "orders", old.a.pool)
			old.a.WithDispatcher(d)
			before := r.sub
			before.Name = "previous"
			stageInventory(t, old, 1, before).commit(t)
			checkNoticeCount(t, old, 0)
			if prior == "sent" {
				r.savePriorDelivery(t)
			}
			stageInventory(t, h, 1, r.sub).commit(t)
			checkNoticeCount(t, h, 1)
			original := aliasFindingStamp(t, old, subscriptionKey(r.sub))
			replacement := aliasFindingStamp(t, h, subscriptionKey(r.sub))
			if original == replacement {
				t.Fatal("expected two distinct creation instants")
			}
			d.BindSubscriptionFindings(t.Context(), "orders", h.a.pool)
			h.a.ResumeSubscriptionNotices(t.Context())
			r.drain(t, d, 1)
			checkNoticeCount(t, h, 0)
			r.checkAliasHistory(t, prior, original, replacement)
			stageInventory(t, h, 2, r.sub).commit(t)
			r.drain(t, d, 0)
			stageInventory(t, h, 3).commit(t)
			r.drain(t, d, 1)
			if len(r.sink.calls) != 2 || r.sink.calls[0].Resolve || !r.sink.calls[1].Resolve ||
				r.sink.calls[1].Data["finding_created_at"] != replacement {
				t.Fatalf("wanted just the replacement opening and closure: %+v", r.sink.calls)
			}
		})
	}
}

func aliasFindingStamp(t *testing.T, h *signalHistory, key string) string {
	t.Helper()
	const q = `SELECT created_at FROM sage.findings
        WHERE category='subscription_errors' AND object_identifier=$1 AND status='open'`
	var created time.Time
	if err := h.a.pool.QueryRow(t.Context(), q, key).Scan(&created); err != nil {
		t.Fatalf("read finding episode: %v", err)
	}
	return created.UTC().Format(time.RFC3339Nano)
}

// Record the earlier process's completed attempt through the real control
// store. The old cluster is historical, so it has no live sender here.
func (r *routeStores) savePriorDelivery(t *testing.T) {
	t.Helper()
	store := notify.NewPoolStore(r.control, nil)
	now := time.Now()
	rows, err := store.ClaimDue(t.Context(), now, 1)
	if err != nil || len(rows) != 1 || rows[0].Event != "finding_opened" {
		t.Fatalf("claim prior opening: %d rows, %v", len(rows), err)
	}
	complete := notify.AttemptOutcome{Status: "sent", Attempts: 1, NextAttemptAt: now}
	if err := store.FinishAttempt(t.Context(), rows[0].ID, complete); err != nil {
		t.Fatalf("persist prior delivery: %v", err)
	}
}

func (r *routeStores) checkAliasHistory(t *testing.T, prior, old, next string) {
	t.Helper()
	if prior == "pending" {
		prior = "cancelled"
	}
	const q = `SELECT count(*),
        count(*) FILTER(WHERE payload#>>'{data,finding_created_at}'=$1 AND status=$2),
        count(*) FILTER(WHERE payload#>>'{data,finding_created_at}'=$3
            AND status='sent' AND attempts=1) FROM sage.notification_outbox`
	var total, previous, current int
	err := r.control.QueryRow(t.Context(), q, old, prior, next).Scan(&total, &previous, &current)
	if err != nil || total != 2 || previous != 1 || current != 1 {
		t.Fatalf("route history has %d rows, prior %s=%d, new sent=%d: %v",
			total, prior, previous, current, err)
	}
}
