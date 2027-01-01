package notify

import (
	"testing"
	"time"
)

// The sender is the local capture inside the disposable runner. Recreate the
// dispatcher at each transition so it must consult the persisted state.
func TestUpgradeRetirementPausedChannel(t *testing.T) {
	o, seq := newOutboxDB(t, 200, 200)
	d := o.dispatcher(t)
	opening, closeEvent := upgradePair("U4")
	ctx := t.Context()
	if got, err := d.Submit(ctx, opening); err != nil || got.Enqueued != 1 {
		t.Fatalf("stage old source: %+v %v", got, err)
	}
	if got, err := d.DrainOutbox(ctx); err != nil || got.Sent != 1 {
		t.Fatalf("initial warning: %+v %v", got, err)
	}
	const active = "SELECT count(*) FROM sage.notification_state WHERE channel_id=$1 AND open"
	setUpgradeChannel(t, o, false)
	_, other := upgradePair("U5")
	submitQuietRetirement(t, o.dispatcher(t), other)
	if n := o.count(t, active); n != 1 {
		t.Fatalf("changed the wrong check: %d open", n)
	}
	for range 2 {
		submitQuietRetirement(t, o.dispatcher(t), closeEvent)
	}
	if n := o.count(t, active); n != 0 {
		t.Errorf("paused channel retained %d retired alerts", n)
	}
	setUpgradeChannel(t, o, true)
	o.clock.Advance(2 * time.Hour)
	for range 2 {
		if got, err := o.dispatcher(t).DrainOutbox(ctx); err != nil || got != (DrainResult{}) {
			t.Errorf("retired alert came back after resume: %+v %v", got, err)
		}
	}
	if hits, accepted := seq.counts(); hits != 1 || accepted != 1 {
		t.Fatalf("wanted the initial warning only: %d attempts, %d received", hits, accepted)
	}
}

func setUpgradeChannel(t *testing.T, o *outboxDB, enabled bool) {
	t.Helper()
	result, err := o.pool.Exec(t.Context(),
		"UPDATE sage.notification_channels SET enabled=$1 WHERE id=$2", enabled, o.ch)
	if err != nil || result.RowsAffected() != 1 {
		t.Fatalf("change local channel state: %v %v", result, err)
	}
}

func upgradePair(check string) (Event, Event) {
	key := "PostgreSQL 14 to 19 via pg_upgrade: " + check
	const category = "upgrade_readiness"
	e := FindingOpenedEvent("Old source", "Check", "orders", category, key, "warning")
	c := FindingResolvedEvent("Old source", "orders", category, key, "warning")
	c.Data["resolution"] = IdentityRetired
	return e, c
}

func submitQuietRetirement(t *testing.T, d *Dispatcher, e Event) {
	t.Helper()
	got, err := d.Submit(t.Context(), e)
	if err != nil || got.Enqueued != 0 || got.Delivered != 0 || got.Refused+got.Failed != 0 {
		t.Fatalf("retirement should be local only: %+v, %v", got, err)
	}
}

// The real store sees concurrent workers in TestOutboxDB_RetryThenDeliverOnceAcrossTwoDispatchers.
// Here an earlier closure must not consume a new episode with the same display key.
func TestUpgradeRetirementGeneration(t *testing.T) {
	r := newSubscriptionDelivery(t, "local")
	opening, closeEvent := upgradePair("U5")
	opening.Data["finding_id"], closeEvent.Data["finding_id"] = "102", "101"
	r.submit(t, opening)
	if got := r.drain(t); got.Sent != 1 {
		t.Fatalf("missing opening: %+v", got)
	}
	r.store.AddChannel(Channel{ID: 1, Type: "teams", Enabled: false, Name: "local"})
	submitQuietRetirement(t, r.d, closeEvent)
	if got := r.store.States(); len(got) != 1 || !got[0].Open {
		t.Fatalf("wrong generation closed: %+v", got)
	}
	closeEvent.Data["finding_id"] = "102"
	submitQuietRetirement(t, r.d, closeEvent)
	if got := r.store.States(); len(got) != 1 || got[0].Open || r.sink.callCount() != 1 {
		t.Fatalf("exact generation was not silently closed: %+v", got)
	}
}

// Simulate a worker dying after a reminder was leased. The replacement must
// check the route again, including when the channel was paused in between.
func TestUpgradeRetirementLeasedReminder(t *testing.T) {
	for _, retire := range []bool{false, true} {
		t.Run(map[bool]string{false: "current", true: "retired"}[retire], func(t *testing.T) {
			o, seq := newOutboxDB(t, 200, 200)
			d, ctx := o.dispatcher(t), t.Context()
			opening, closed := upgradePair("U5")
			if got, err := d.Submit(ctx, opening); err != nil || got.Enqueued != 1 {
				t.Fatalf("submit opening: %+v, %v", got, err)
			}
			if got, err := d.DrainOutbox(ctx); err != nil || got.Sent != 1 {
				t.Fatalf("send opening: %+v, %v", got, err)
			}
			o.clock.Advance(2 * time.Hour)
			if n, err := d.queueReminders(ctx, o.clock.Now()); err != nil || n != 1 {
				t.Fatalf("wanted one repeat, got %d: %v", n, err)
			}
			rows, err := o.store.ClaimDue(ctx, o.clock.Now(), 1)
			if err != nil || len(rows) != 1 || rows[0].DedupKey != opening.DedupKey {
				t.Fatalf("leased reminder: %d rows, %v", len(rows), err)
			}
			setUpgradeChannel(t, o, false)
			want, sends := DrainResult{Sent: 1}, 2
			if retire {
				submitQuietRetirement(t, o.dispatcher(t), closed)
				want, sends = DrainResult{Cancelled: 1}, 1
			}
			setUpgradeChannel(t, o, true)
			o.clock.Advance(outboxLease + time.Second)
			if got, err := o.dispatcher(t).DrainOutbox(ctx); err != nil || got != want {
				t.Errorf("recovered %+v, want %+v: %v", got, want, err)
			}
			if hits, ok := seq.counts(); hits != sends || ok != sends {
				t.Errorf("expected %d deliveries, got %d hits, %d accepted", sends, hits, ok)
			}
			const busy = "SELECT count(*) FROM sage.notification_outbox WHERE channel_id=$1" +
				" AND status IN ('pending','sending')"
			if n := o.count(t, busy); n != 0 {
				t.Fatalf("left %d entries waiting", n)
			}
		})
	}
}
