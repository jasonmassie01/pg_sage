package main

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pg-sage/sidecar/internal/alerting"
	"github.com/pg-sage/sidecar/internal/config"
	"github.com/pg-sage/sidecar/internal/notify"
)

// alerting-06 CHECK-04: a live change of alerting.cooldown_minutes reaches
// the running notification dispatchers and the YAML managers' throttles,
// so the next deferral follows it without a restart.
// No concurrent access tests beyond the owner's mutex: Commit and add
// both take it; the dispatcher's policy swap is covered in notify.

func alertingSnapshot(a config.AlertingConfig) config.ConfigSnapshot {
	return config.ConfigSnapshot{Config: &config.Config{Alerting: a}}
}

func ownerDispatcher(t *testing.T, a config.AlertingConfig) (*notify.Dispatcher,
	*notify.MemoryStore) {
	t.Helper()
	store := notify.NewMemoryStore()
	id := store.AddChannel(notify.Channel{Name: "local", Type: "local", Enabled: true})
	for _, ev := range []string{"finding_opened", "finding_resolved"} {
		store.AddRule(notify.Rule{ChannelID: id, Event: ev, MinSeverity: "info",
			Enabled: true})
	}
	d := notify.NewDispatcherWithStore(store, func(string, string, ...any) {})
	d.RegisterSender(cadenceSink{})
	d.UseOutbox(store)
	d.SetAlertPolicy(notifyAlertPolicy(&config.Config{Alerting: a}))
	return d, store
}

func queueOwnerWarning(t *testing.T, d *notify.Dispatcher, resolved bool) {
	t.Helper()
	evt := notify.FindingOpenedEvent("Bloat", "{}", "db1", "bloat", "t", "warning")
	if resolved {
		evt = notify.FindingResolvedEvent("Bloat", "db1", "bloat", "t", "warning")
	}
	got, err := d.Submit(t.Context(), evt)
	if err != nil || got != (notify.DispatchResult{Enqueued: 1}) {
		t.Fatalf("queue %s: %+v, %v", evt.Type, got, err)
	}
}

// Measure each scheduled reopening from the first warning in the sequence.
func reopenDelay(
	t *testing.T, d *notify.Dispatcher, store *notify.MemoryStore, start time.Time,
) time.Duration {
	t.Helper()
	queueOwnerWarning(t, d, true)
	queueOwnerWarning(t, d, false)
	out := store.Outbox()
	if len(out) < 3 {
		t.Fatalf("expected opening, resolution and reopen, got %d entries", len(out))
	}
	last := out[len(out)-1]
	if last.Event != "finding_opened" || last.Status != "pending" {
		t.Fatal("missing pending reopen")
	}
	return last.NextAttemptAt.Sub(start)
}

func drainOwnerAlerts(t *testing.T, d *notify.Dispatcher, sent int) {
	t.Helper()
	got, err := d.DrainOutbox(t.Context())
	if err != nil || got != (notify.DrainResult{Sent: sent}) {
		t.Fatalf("drain: %+v, %v, want %d sent", got, err, sent)
	}
}

// Only a delivered opening starts a cooldown. Check the receipt at each
// boundary, including the initial warning at virtual time zero.
func deliverOwnerWarning(
	t *testing.T, d *notify.Dispatcher, store *notify.MemoryStore, wait time.Duration,
) {
	t.Helper()
	if wait > 0 {
		drainOwnerAlerts(t, d, 1) // resolution only
		time.Sleep(wait - time.Nanosecond)
		drainOwnerAlerts(t, d, 0)
		time.Sleep(time.Nanosecond)
	}
	drainOwnerAlerts(t, d, 1)
	out := store.Outbox()
	if len(out) == 0 {
		t.Fatal("missing opening receipt")
	}
	last := out[len(out)-1]
	if last.Event != "finding_opened" || last.Status != "sent" ||
		!last.NextAttemptAt.Equal(time.Now()) {
		t.Fatal("expected a sent opening at the cooldown boundary")
	}
}

func TestAlertingOwner_UnsentOpeningStartsNoCooldown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, store := ownerDispatcher(t, config.AlertingConfig{CooldownMinutes: 15, Timezone: "UTC"})
		queueOwnerWarning(t, d, false)
		if got := reopenDelay(t, d, store, time.Now()); got != 0 {
			t.Fatalf("reopen after an undelivered warning waited %v, want immediate", got)
		}
		out := store.Outbox()
		if len(out) != 3 || out[0].Status != "cancelled" || len(store.Deliveries()) != 0 {
			t.Fatal("expected the original pending warning to be cancelled without delivery")
		}
	})
}

func TestAlertingOwner_LiveCooldownChangesTheNextDeferral(t *testing.T) {
	synctest.Test(t, checkLiveCooldownDeferral)
}

func checkLiveCooldownDeferral(t *testing.T) {
	before := config.AlertingConfig{CooldownMinutes: 15, Timezone: "UTC"}
	d, store := ownerDispatcher(t, before)
	o := newAlertingOwner()
	o.addDispatcher(d)
	queueOwnerWarning(t, d, false)
	deliverOwnerWarning(t, d, store, 0)
	start := time.Now()
	if got := reopenDelay(t, d, store, start); got < 25*time.Minute || got > 31*time.Minute {
		t.Fatalf("reopen delay before = %v, want the 30m warning floor", got)
	}
	deliverOwnerWarning(t, d, store, 30*time.Minute)
	after := before
	after.CooldownMinutes = 120
	p, err := o.Prepare(context.Background(), alertingSnapshot(before), alertingSnapshot(after))
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if err := p.Commit(context.Background()); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	// The second episode waits 120m from the reopened alert's own time.
	if got := reopenDelay(t, d, store, start); got < 145*time.Minute || got > 151*time.Minute {
		t.Fatalf("reopen delay after = %v, want 30m + 120m", got)
	}
	deliverOwnerWarning(t, d, store, 120*time.Minute)
}

func TestAlertingOwner_PrepareRefusesInvalidValues(t *testing.T) {
	o := newAlertingOwner()
	ok := config.AlertingConfig{CooldownMinutes: 15}
	for name, bad := range map[string]config.AlertingConfig{
		"timezone":    {Timezone: "Nowhere/City"},
		"quiet hours": {QuietHoursStart: "25:00", QuietHoursEnd: "06:00"},
	} {
		_, err := o.Prepare(context.Background(), alertingSnapshot(ok), alertingSnapshot(bad))
		if err == nil || !strings.Contains(err.Error(), "alerting.") {
			t.Errorf("%s: Prepare err = %v, want a refusal naming the field", name, err)
		}
	}
	if _, err := o.Prepare(context.Background(), alertingSnapshot(ok),
		config.ConfigSnapshot{}); err == nil {
		t.Error("Prepare accepted a nil desired config")
	}
}

func TestAlertingOwner_CommitAndRollbackReachThrottles(t *testing.T) {
	o := newAlertingOwner()
	th := alerting.NewThrottle(15, "", "", "UTC")
	o.addThrottle(th)
	night := time.Date(2026, 11, 12, 23, 0, 0, 0, time.UTC)
	before := config.AlertingConfig{CooldownMinutes: 15}
	after := config.AlertingConfig{CooldownMinutes: 15, QuietHoursStart: "22:00",
		QuietHoursEnd: "06:00"}
	p, err := o.Prepare(context.Background(), alertingSnapshot(before), alertingSnapshot(after))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !th.IsQuietHours(night) {
		t.Fatal("committed quiet hours did not reach the throttle")
	}
	if err := p.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	if th.IsQuietHours(night) {
		t.Fatal("rollback left the new quiet hours on the throttle")
	}
	if o.Name() != config.AlertingOwner {
		t.Fatalf("Name = %q", o.Name())
	}
}

func TestOwnersForMode_RegistersAlertingEverywhere(t *testing.T) {
	for _, mode := range []string{"standalone", "fleet"} {
		c := modeConfig(mode)
		found := false
		for _, o := range ownersForMode(c) {
			found = found || o == config.AlertingOwner
		}
		if !found {
			t.Errorf("%s mode does not register the alerting owner", mode)
		}
	}
}
