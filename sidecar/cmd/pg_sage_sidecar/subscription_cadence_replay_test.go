package main

import (
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/notify"
)

// A previous cycle committed a close but stopped before relaying it. A
// replacement must not lease it early or wait 120 seconds for another scan.
func TestSubscriptionCadenceHandoffReplay(t *testing.T) {
	r := newCadenceReload(t, false)
	r.insertObservation(t)
	r.renew(t)
	r.submit(t)
	r.checkRoute(t, "sent", 1)
	const closeFinding = `WITH closed AS (
        UPDATE sage.findings SET status='resolved',resolved_at=now()
        WHERE id=$1 AND status='open'
        RETURNING id,created_at,category,object_identifier,title,severity)
        INSERT INTO sage.subscription_notice
          (database_name,category,object_identifier,finding_id,finding_created_at,
           title,severity,closing)
        SELECT $2,category,object_identifier,id,created_at,title,severity,true FROM closed`
	tag, err := r.db.Exec(t.Context(), closeFinding, r.id, "orders")
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("commit owed closure: %v %v", tag, err)
	}
	prepared := false
	runtimeBuilt = func(rt *databaseRuntime) {
		if rt.spec.Name != "orders" {
			return
		}
		eventually(t, 30*time.Second, "first review before acceptance", func() bool {
			return !rt.analyzer.LastSuccess().IsZero()
		})
		prepared = true
		if r.waitingClosure(t) != 1 {
			t.Error("candidate consumed a closure before publication")
		}
		r.checkClosures(t, 0)
	}
	if err := changeCadence(t.Context(), 120); err != nil || !prepared {
		t.Fatalf("replacement did not reach publication: %v", err)
	}
	eventually(t, 5*time.Second, "closure replay at publication", func() bool {
		return r.waitingClosure(t) == 0
	})
	r.checkClosures(t, 1)
	r.checkClosures(t, 1)
}

func (r *cadenceReload) waitingClosure(t *testing.T) int {
	t.Helper()
	var count int
	const q = `SELECT count(*) FROM sage.subscription_notice WHERE finding_id=$1 AND closing`
	if err := r.db.QueryRow(t.Context(), q, r.id).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func (r *cadenceReload) checkClosures(t *testing.T, want int) {
	t.Helper()
	expected := notify.FindingResolvedEvent("", "orders", "subscription_errors", r.key, "critical")
	if _, err := r.dispatcher.DrainOutbox(t.Context()); err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, call := range r.store.Deliveries() {
		if !call.Event.Resolve || call.Event.DedupKey != expected.DedupKey {
			continue
		}
		if call.Status != "sent" || call.Event.Type != expected.Type {
			t.Errorf("unexpected closure %s via %s", call.Event.Type, call.Status)
		}
		count++
	}
	if count != want {
		t.Errorf("got %d matching closures, expected %d", count, want)
	}
}
