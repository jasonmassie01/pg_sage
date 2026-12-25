package notify

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Offline transport. No webhook, chat token or remote network is involved.
type pageRecorder struct {
	hits atomic.Int32
	err  error
}

func (*pageRecorder) Type() string { return "record" }

func (r *pageRecorder) Send(_ context.Context, _ Channel, _ Event) error {
	r.hits.Add(1)
	return r.err
}

func pageRig(t *testing.T) (*Dispatcher, *MemoryStore, *pageRecorder, *fakeClock) {
	t.Helper()
	m, sink := NewMemoryStore(), &pageRecorder{}
	id := m.AddChannel(Channel{Type: sink.Type(), Name: "local", Enabled: true})
	m.AddRule(Rule{Event: ClassRuleEvent(ClassPage), ChannelID: id,
		DeliveryClass: string(ClassPage), Enabled: true, MinSeverity: "critical"})
	d := NewDispatcherWithStore(m, func(string, string, ...any) {})
	clock := &fakeClock{now: time.Now().UTC()}
	d.now = clock.Now
	d.RegisterSender(sink)
	d.UseOutbox(m)
	return d, m, sink, clock
}

func stampedPage(at time.Time) Event {
	return Event{Type: "action_failed", Severity: "critical", DedupKey: "plan_recovery:one",
		Subject: "Plan halted", Data: map[string]any{
			"database": "orders", DataPlanRecovery: "failed", DataRollbackFailed: true,
			"recovery_ticket": "14/e5cbeba4-8d4e-4df7-8cd5-b51fdb093a08",
			"recovery_until":  at.Add(24 * time.Hour).Format(time.RFC3339Nano),
		}}
}

func TestRecoveryQueueConcurrentScheduleOnce(t *testing.T) {
	d, m, _, c := pageRig(t)
	evt := stampedPage(c.Now())
	var wg sync.WaitGroup
	var queued, suppressed atomic.Int32
	for range 16 {
		wg.Go(func() {
			r, err := d.Submit(t.Context(), evt)
			if err != nil || r.Refused != 0 || r.Failed != 0 {
				t.Errorf("submit=%+v err=%v", r, err)
			}
			queued.Add(int32(r.Enqueued))
			suppressed.Add(int32(r.Suppressed))
		})
	}
	wg.Wait()
	if queued.Load() != 1 || suppressed.Load() != 15 || len(m.Outbox()) != 1 {
		t.Fatalf("queued=%d suppressed=%d entries=%d", queued.Load(), suppressed.Load(),
			len(m.Outbox()))
	}
	st := m.States()
	if len(st) != 1 || st[0].Open || st[0].LastSentAt != c.Now() ||
		st[0].Key.DedupKey != evt.DedupKey || st[0].Payload != nil {
		t.Fatalf("expected one closed marker without reminders, got %+v", st)
	}
}

func TestRecoveryQueueWaitsForSourceAndExpires(t *testing.T) {
	d, m, sink, c := pageRig(t)
	evt := stampedPage(c.Now())
	if r, err := d.Submit(t.Context(), evt); err != nil || r.Enqueued != 1 {
		t.Fatalf("submit=%+v err=%v", r, err)
	}
	if r, err := d.DrainOutbox(t.Context()); err != nil || r.Sent != 0 || sink.hits.Load() != 0 {
		t.Fatalf("unbound source cannot send, drain=%+v err=%v", r, err)
	}
	pending := m.Outbox()[0]
	if pending.Status != "pending" || pending.Attempts != 0 ||
		!pending.NextAttemptAt.After(c.Now()) {
		t.Fatalf("awaiting startup consumed a delivery attempt: %+v", pending)
	}
	c.Advance(24 * time.Hour)
	if r, err := d.DrainOutbox(t.Context()); err != nil || r.Sent != 0 ||
		sink.hits.Load() != 0 || m.Outbox()[0].Status != "cancelled" {
		t.Fatalf("a stale page must expire without sending, drain=%+v err=%v", r, err)
	}
	if err := m.PurgeOutbox(t.Context(), c.Now().Add(-7*24*time.Hour)); err != nil ||
		len(m.States()) != 1 {
		t.Fatalf("purged the marker during its replay horizon: %d %v", len(m.States()), err)
	}
}

func TestRecoveryQueueScheduleFailureCanRetry(t *testing.T) {
	d, m, _, c := pageRig(t)
	evt := stampedPage(c.Now())
	m.FailSchedule = errors.New("simulated write failure")
	r, err := d.Submit(t.Context(), evt)
	if err != nil || r.Refused != 1 || len(m.States()) != 0 || len(m.Outbox()) != 0 {
		t.Fatalf("failed scheduling left state=%d entries=%d %+v %v",
			len(m.States()), len(m.Outbox()), r, err)
	}
	m.FailSchedule = nil
	if r, err = d.Submit(t.Context(), evt); err != nil || r.Enqueued != 1 ||
		len(m.States()) != 1 || len(m.Outbox()) != 1 {
		t.Fatalf("retry lost the failed schedule: %+v %v", r, err)
	}
}

func TestRecoveryQueueOtherEventsUnchanged(t *testing.T) {
	d, m, sink, c := pageRig(t)
	evt := stampedPage(c.Now())
	delete(evt.Data, "recovery_ticket")
	delete(evt.Data, "recovery_until")
	for range 2 {
		if r, err := d.Submit(t.Context(), evt); err != nil || r.Enqueued != 1 {
			t.Fatalf("ordinary Page changed: %+v err=%v", r, err)
		}
	}
	if r, err := d.DrainOutbox(t.Context()); err != nil || r.Sent != 2 ||
		len(m.States()) != 0 || sink.hits.Load() != 2 {
		t.Fatalf("unexpected change to ordinary routing: %+v err=%v", r, err)
	}
}

func TestRecoveryQueueReplacementDuringCheck(t *testing.T) {
	d, m, sink, c := pageRig(t)
	old, stop := context.WithCancel(t.Context())
	defer stop()
	active := d.BindPlanRecovery(old, "orders", func(context.Context, string) (bool, error) {
		d.BindPlanRecovery(t.Context(), "orders", func(context.Context, string) (bool, error) {
			return false, nil
		})
		stop()
		return true, nil
	})
	if active == nil || !active() {
		t.Fatal("first registration missing")
	}
	r, err := d.Submit(t.Context(), stampedPage(c.Now()))
	if err != nil || r.Enqueued != 1 {
		t.Fatalf("submit=%+v err=%v", r, err)
	}
	if result, err := d.DrainOutbox(t.Context()); err != nil || result.Sent != 0 ||
		sink.hits.Load() != 0 || active() || m.Outbox()[0].Status != "pending" {
		t.Fatalf("superseded checker authorized a stale page: %+v err=%v", result, err)
	}
	c.Advance(time.Minute)
	if result, err := d.DrainOutbox(t.Context()); err != nil || result.Sent != 0 ||
		sink.hits.Load() != 0 || m.Outbox()[0].Status != "cancelled" {
		t.Fatalf("new source failed to cancel stale page: %+v err=%v", result, err)
	}
}

func TestRecoveryQueueInvalidOrUnknownSourceNeverSends(t *testing.T) {
	d, m, sink, c := pageRig(t)
	d.BindPlanRecovery(t.Context(), "orders", func(context.Context, string) (bool, error) {
		return false, errors.New("PRIVATE_TEST_DETAIL")
	})
	for _, field := range []string{"recovery_ticket", "recovery_until", "unrelated"} {
		evt := stampedPage(c.Now())
		evt.DedupKey += field
		evt.Data[field] = ""
		if r, err := d.Submit(t.Context(), evt); err != nil || r.Enqueued != 1 {
			t.Fatalf("submit=%+v err=%v", r, err)
		}
	}
	if r, err := d.DrainOutbox(t.Context()); err != nil || r.Sent != 0 ||
		sink.hits.Load() != 0 || len(m.Outbox()) != 3 {
		t.Fatalf("invalid source reached a sender: %+v err=%v", r, err)
	}
	var waiting, cancelled int
	for _, row := range m.Outbox() {
		switch row.Status {
		case "pending":
			waiting++
			if row.Attempts != 0 || row.LastError == "PRIVATE_TEST_DETAIL" {
				t.Fatal("uncertain read consumed attempts or leaked source error")
			}
		case "cancelled":
			cancelled++
		}
	}
	if waiting != 1 || cancelled != 2 {
		t.Fatalf("waiting=%d cancelled=%d", waiting, cancelled)
	}
}

func TestRecoveryQueueIncompleteStampNeverSends(t *testing.T) {
	d, m, sink, c := pageRig(t)
	evt := stampedPage(c.Now())
	delete(evt.Data, "recovery_ticket")
	if r, err := d.Submit(t.Context(), evt); err != nil || r.Enqueued != 1 {
		t.Fatalf("submit=%+v err=%v", r, err)
	}
	if r, err := d.DrainOutbox(t.Context()); err != nil || r.Sent != 0 ||
		sink.hits.Load() != 0 || len(m.Outbox()) != 1 ||
		m.Outbox()[0].Status != "cancelled" || m.Outbox()[0].Attempts != 0 {
		t.Fatalf("incomplete stamp treated as an ordinary unguarded page: %+v err=%v", r, err)
	}
}

func TestRecoveryQueueRequiresAnActiveOutboxBinding(t *testing.T) {
	check := func(context.Context, string) (bool, error) { return true, nil }
	d := NewDispatcherWithStore(NewMemoryStore(), func(string, string, ...any) {})
	if d.BindPlanRecovery(t.Context(), "orders", check) != nil {
		t.Fatal("direct dispatcher accepted a replay source")
	}
	d.UseOutbox(NewMemoryStore())
	expired, stop := context.WithCancel(t.Context())
	stop()
	if d.BindPlanRecovery(expired, "orders", check) != nil ||
		d.BindPlanRecovery(t.Context(), "orders", nil) != nil ||
		d.BindPlanRecovery(t.Context(), "", check) != nil {
		t.Fatal("an inactive or unscoped source could replay")
	}
}
