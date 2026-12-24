package changeplan

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pg-sage/sidecar/internal/notify"
)

// Only the transport and clock-independent delivery store are in memory.
// The real dispatcher must enqueue a Page despite quiet hours and a database mute.
type recoverySink struct {
	messages chan notify.Event
	err      error
}

func (*recoverySink) Type() string { return "offline" }

func (s *recoverySink) Send(_ context.Context, _ notify.Channel, evt notify.Event) error {
	s.messages <- evt
	return s.err
}

func recoveryChannel(t *testing.T, sink *recoverySink) *notify.Dispatcher {
	t.Helper()
	m := notify.NewMemoryStore()
	now := time.Now().UTC()
	ch := m.AddChannel(notify.Channel{Type: sink.Type(), Name: "offline", Enabled: true,
		QuietStart: now.Add(-time.Hour).Format("15:04"),
		QuietEnd:   now.Add(time.Hour).Format("15:04"), QuietTZ: "UTC"})
	m.AddRule(notify.Rule{Event: notify.ClassRuleEvent(notify.ClassPage),
		ChannelID: ch, MinSeverity: "critical", Enabled: true,
		DeliveryClass: string(notify.ClassPage)})
	_, err := m.PutMute(t.Context(), notify.Mute{Database: "db1", Until: now.Add(time.Hour),
		Actor: "test", Reason: "scheduled maintenance"})
	if err != nil {
		t.Fatal(err)
	}
	d := notify.NewDispatcherWithStore(m, func(string, string, ...any) {})
	d.UseOutbox(m)
	d.SetAskBatch(10 * time.Minute)
	d.RegisterSender(sink)
	return d
}

func TestRecoveryDeliveryThroughMutedOutbox(t *testing.T) {
	f := newEngineFixture(t, "recovery_delivery")
	f.exec.rollbackErr = errors.New("PRIVATE_TEST_DETAIL")
	p := f.approved(chain(1, 101))
	got := f.runUntil(p.ID, "regressed", 12)
	events := f.notes.sent()
	if got.Status != StatusHalted || len(events) != 1 {
		t.Fatalf("status %s event count %d", got.Status, len(events))
	}
	for _, problem := range []error{nil, errors.New("fixture transport down")} {
		sink := &recoverySink{messages: make(chan notify.Event, 4), err: problem}
		d := recoveryChannel(t, sink)
		r, err := d.Submit(t.Context(), events[0])
		if err != nil || r != (notify.DispatchResult{Enqueued: 1}) {
			t.Fatalf("expected one pending recovery page, got %+v err=%v", r, err)
		}
		want := notify.DrainResult{Sent: 1}
		if problem != nil {
			want = notify.DrainResult{Retried: 1}
		}
		drain, err := d.DrainOutbox(t.Context())
		if err != nil || drain != want || len(sink.messages) != 1 {
			t.Fatalf("drain=%+v err=%v attempts=%d", drain, err, len(sink.messages))
		}
		got := <-sink.messages
		if got.Subject != events[0].Subject || got.Body != events[0].Body ||
			!strings.Contains(got.Body, "db1") || strings.Contains(got.Body, "PRIVATE_TEST_DETAIL") {
			t.Fatal("outbox lost the safe, database-specific recovery message")
		}
	}
}

func TestRecoveryPageAbsentOrInvalidReceipt(t *testing.T) {
	e := &Engine{}
	e.cfg.Database = "orders"
	p := Plan{ID: 149, Goal: "PRIVATE_TEST_DETAIL"}
	var zero int64
	for _, id := range []*int64{nil, &zero} {
		st := Step{ID: 17, Ordinal: 5, Kind: KindAction}
		st.Runtime.State, st.Runtime.Verdict = StateFailed, OutcomeExpired
		st.Runtime.ActionLogID = id
		evt := e.haltedEvent(p, st, "PRIVATE_TEST_DETAIL")
		if notify.ClassOf(evt) != notify.ClassPage ||
			strings.Contains(evt.Body, "PRIVATE_TEST_DETAIL") ||
			strings.Contains(evt.Body, "action #0") ||
			!strings.Contains(evt.Body, "149") || !strings.Contains(evt.Body, "5") ||
			!strings.Contains(strings.ToLower(evt.Body), "missing") {
			t.Fatal("a missing receipt needs safe, explicit recovery instructions")
		}
		e.cfg.Database = "ledger"
		other := e.haltedEvent(p, st, "")
		if other.DedupKey == evt.DedupKey {
			t.Error("same-numbered incidents must stay separate per database")
		}
		e.cfg.Database = "orders"
	}
}

// The Ask batch's footer tells readers to approve, reject or snooze each item.
// A workload check must retain its own text, including in a busy Ask window.
func TestRecoveryDeliveryKeepsInspectionOutOfApprovalBatch(t *testing.T) {
	sink := &recoverySink{messages: make(chan notify.Event, 4)}
	m := notify.NewMemoryStore()
	ch := m.AddChannel(notify.Channel{Type: sink.Type(), Name: "offline", Enabled: true})
	m.AddRule(notify.Rule{Event: notify.ClassRuleEvent(notify.ClassAsk),
		ChannelID: ch, MinSeverity: "info", Enabled: true,
		DeliveryClass: string(notify.ClassAsk)})
	d := notify.NewDispatcherWithStore(m, func(string, string, ...any) {})
	d.UseOutbox(m)
	d.SetAskBatch(10 * time.Minute)
	d.RegisterSender(sink)
	e := &Engine{}
	e.cfg.Database = "orders"
	id := int64(123)
	st := Step{ID: 5, Ordinal: 2, Kind: KindAction}
	st.Runtime.State, st.Runtime.Verdict, st.Runtime.ActionLogID = StateReverted,
		OutcomeRegressed, &id
	inspection := e.haltedEvent(Plan{ID: 14}, st, "PRIVATE_TEST_DETAIL")
	approval := notify.Event{Type: "approval_needed", Severity: "warning",
		Subject: "ordinary", Data: map[string]any{"database": "orders"}}
	for _, evt := range []notify.Event{approval, inspection, approval} {
		if result, err := d.Submit(t.Context(), evt); err != nil || result.Enqueued != 1 {
			t.Fatalf("submit=%+v err=%v", result, err)
		}
	}
	drain, err := d.DrainOutbox(t.Context())
	if err != nil || drain.Sent != 1 || len(sink.messages) != 1 {
		t.Fatalf("only the inspection should be sent now, drain=%+v err=%v", drain, err)
	}
	got := <-sink.messages
	want := inspection.Body + "\nOpen pg_sage, then Changes."
	if got.Body != want || !strings.Contains(got.Body, "123") ||
		strings.Contains(strings.ToLower(got.Body), "approve") || notify.NeverMuted(got) ||
		notify.ClassOf(got) != notify.ClassAsk || len(m.States()) != 1 {
		t.Error("a confirmed rollback must remain a separate, mutable review request")
	}
}

// An external rollback can happen before enough post-change observations arrive.
// It must not be presented as approval or evidence that the workload recovered.
func TestRecoveryDeliveryOutsideRollbackOnInconclusive(t *testing.T) {
	f := newEngineFixture(t, "recovery_external")
	p := f.approved(chain(1, 101))
	f.tick()
	f.tick()
	f.judgeAll(p.ID, "insufficient_evidence", "rolled_back")
	for range 6 {
		f.tick()
	}
	got := f.get(p.ID)
	st := got.Steps[0].Runtime
	if got.Status != StatusHalted || st.State != StateReverted ||
		st.Verdict != OutcomeInconclusive || f.exec.rollbackCount() != 0 {
		t.Fatalf("verifier rollback: %s step=%s verdict=%s", got.Status, st.State, st.Verdict)
	}
	items, err := f.store.ListNeedingPerson(t.Context())
	if err != nil || len(items) != 1 || items[0].Recovery == nil ||
		items[0].Recovery.Verdict != OutcomeInconclusive || items[0].Recovery.Step != 1 {
		t.Fatalf("missing inspection after an external rollback, count=%d err=%v", len(items), err)
	}
	events := f.notes.sent()
	if len(events) != 1 || notify.ClassOf(events[0]) != notify.ClassAsk ||
		!strings.Contains(events[0].Body, "workload") {
		t.Error("expected one request to inspect the workload")
	}
}
