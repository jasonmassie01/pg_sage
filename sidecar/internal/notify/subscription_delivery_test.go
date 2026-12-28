package notify

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pg-sage/sidecar/internal/card"
)

type subscriptionDeliveryRig struct {
	*outboxRig
	sink *mockSender
	key  string
}

func newSubscriptionDelivery(t *testing.T, object string) *subscriptionDeliveryRig {
	t.Helper()
	r := &subscriptionDeliveryRig{newOutboxRig(t, "", ""), newMockSender("teams"), object}
	r.d.RegisterSender(r.sink)
	id := r.store.AddChannel(Channel{Type: "teams", Enabled: true, Name: "local"})
	for _, kind := range []string{"finding_opened", "finding_critical"} {
		r.store.AddRule(Rule{Event: kind, ChannelID: id, Enabled: true, MinSeverity: "info"})
	}
	return r
}

// Exercise the real Submit/DrainOutbox path on both sides of the fix. Older
// dispatchers have no binding and send the outbox payload without consulting it.
func (r *subscriptionDeliveryRig) bind(ctx context.Context, db string, p *pgxpool.Pool) {
	if b, ok := any(r.d).(interface {
		BindSubscriptionFindings(context.Context, string, *pgxpool.Pool)
	}); ok {
		b.BindSubscriptionFindings(ctx, db, p)
	}
}

func (r *subscriptionDeliveryRig) open() Event {
	const title = "Subscription astra_old is disabled"
	const category = "subscription_errors"
	e := FindingOpenedEvent(title, "Check the log.", "orders", category, r.key, "critical")
	c := card.FromFact(card.Fact{Title: title, Category: category, Severity: "critical",
		ID:           card.FindingID("orders", category, "subscription", r.key, ""),
		DatabaseName: "orders", Object: r.key})
	e.Card = &c
	return e
}

func (r *subscriptionDeliveryRig) submit(t *testing.T, e Event) {
	t.Helper()
	if got, err := r.d.Submit(t.Context(), e); err != nil || got.Enqueued != 1 {
		t.Fatalf("expected one queued delivery, got %+v, %v", got, err)
	}
}

func retiredSubscriptionAlert(e Event) Event {
	evt := FindingResolvedEvent("", "orders", "subscription_errors", e.Data["object"].(string),
		"critical")
	if e.Type == "finding_critical" {
		evt = ResolvedEvent(e)
	}
	evt.Subject = "Retired alert for " + e.Data["object"].(string)
	evt.Body = "The monitored identity changed. Recovery remains unverified."
	evt.Data["title"], evt.Data["detail"] = evt.Subject, evt.Body
	evt.Data["resolution"] = "identity_retired"
	return evt
}

func TestSignalDeliveryRetirement(t *testing.T) {
	for _, kind := range []string{"finding_opened", "finding_critical"} {
		t.Run(kind, func(t *testing.T) {
			r := newSubscriptionDelivery(t, "subscription-oid:12")
			e := r.open()
			if kind == "finding_critical" {
				e = FindingCriticalEvent("Earlier alert", "", "orders",
					"subscription_errors", r.key)
			}
			r.submit(t, e)
			close := retiredSubscriptionAlert(e)
			r.submit(t, close)
			if got := r.drain(t); got.Sent != 1 || r.sink.callCount() != 1 ||
				r.store.States()[0].Open || r.store.Outbox()[0].Status != "cancelled" {
				t.Fatalf("expected one retirement and no pending trigger, got %+v", got)
			}
			checkRetiredSubscription(t, e, r.sink.calls[0].Event)
			r.clock.Advance(4 * time.Hour)
			if got := r.drain(t); got != (DrainResult{}) {
				t.Fatalf("closed identity still sends reminders: %+v", got)
			}
		})
	}
}

func checkRetiredSubscription(t *testing.T, opening, e Event) {
	t.Helper()
	const evidence = "Recovery remains unverified."
	if !e.Resolve || e.DedupKey != opening.DedupKey || e.Data["resolution"] != "identity_retired" ||
		!strings.Contains(e.Body, evidence) || strings.Contains(e.Body, "issue ended") {
		t.Errorf("retirement became a recovery or lost its routing key: %+v", e)
	}
	raw, err := buildTeamsPayload(Channel{}, e)
	var msg teamsMessage
	if err != nil || json.Unmarshal(raw, &msg) != nil || len(msg.Attachments) != 1 {
		t.Fatalf("invalid Teams card: %v", err)
	}
	blocks := msg.Attachments[0].Content.Body
	if len(blocks) != 3 || blocks[0].Text != e.Subject || blocks[0].Color != "Default" ||
		!strings.Contains(blocks[2].Text, evidence) || strings.Contains(string(raw), "issue ended") {
		t.Errorf("Teams attributed recovery: %s", raw)
	}
	path, b := opsgenieRequest("", e.DedupKey, e)
	note := b.(opsgenieClose).Note
	if !strings.Contains(path, "/close?") || strings.Contains(note, "Resolved") ||
		!strings.Contains(note, evidence) {
		t.Errorf("Opsgenie close lost the qualification: %s %s", path, note)
	}
	pd, err := buildPagerDutyPayload(Channel{}, e, "fixture")
	var v pdEvent
	if err != nil || json.Unmarshal(pd, &v) != nil || v.EventAction != "resolve" ||
		v.DedupKey != opening.DedupKey || v.Payload.CustomDetails["resolution"] != "identity_retired" {
		t.Errorf("PagerDuty did not close the original page: %s %v", pd, err)
	}
}

func TestSignalDeliveryUnboundAndInvalid(t *testing.T) {
	for _, key := range []string{"subscription-oid:42", "subscription-oid:0", "", "subscription:x"} {
		t.Run(key, func(t *testing.T) {
			r := newSubscriptionDelivery(t, key)
			r.bind(t.Context(), "orders", nil)
			r.submit(t, r.open())
			got := r.drain(t)
			row := r.store.Outbox()[0]
			if got.Sent != 0 || row.Attempts != 0 || r.sink.callCount() != 0 {
				t.Fatalf("unverified subscription went to transport: %+v", got)
			}
			if key == "subscription-oid:42" && (row.Status != "pending" ||
				!row.NextAttemptAt.After(r.clock.Now()) || row.LastError == "") {
				t.Errorf("no retry information for an unbound database: %+v", row)
			}
		})
	}
}

func TestSignalDeliveryDatabaseUnavailable(t *testing.T) {
	f := newSubscriptionCatalog(t)
	p := connectTestDB(t)
	p.Close()
	f.bind(t.Context(), "orders", p)
	e := f.open()
	e.Data["detail"] = "ALTER SUBSCRIPTION astra_old ENABLE"
	f.submit(t, e)
	if got := f.drain(t); got.Retried != 1 || got.Sent != 0 || f.sink.callCount() != 0 {
		t.Fatalf("paged before the suppression check could run: %+v", got)
	}
	row := f.store.Outbox()[0]
	if row.Status != "pending" || row.Attempts != 0 || row.LastError == "" ||
		!row.NextAttemptAt.Equal(f.clock.Now().Add(30*time.Second)) {
		t.Fatalf("unread suppression should hold the first attempt: %+v", row)
	}
	f.clock.Advance(4 * time.Hour)
	if got := f.drain(t); got.Reminders != 0 || got.Sent != 0 || f.sink.callCount() != 0 {
		t.Fatalf("sent a reminder without evidence: %+v", got)
	}
	f.bind(t.Context(), "orders", f.db)
	f.clock.Advance(30 * time.Second)
	if got := f.drain(t); got.Sent != 1 || f.sink.callCount() != 1 {
		t.Fatalf("lost the first verified alert after restoration: %+v", got)
	}
	sent := f.sink.calls[0].Event
	raw, err := encodeEvent(sent)
	if err != nil || sent.Card == nil || sent.DedupKey != e.DedupKey ||
		!strings.Contains(sent.Subject, "astra_old") || strings.Contains(string(raw), "ALTER") ||
		sent.Data["reminder"] == true || f.store.Outbox()[0].Attempts != 1 {
		t.Errorf("wrong or unsafe first alert after restoration: %s %v", raw, err)
	}
}
