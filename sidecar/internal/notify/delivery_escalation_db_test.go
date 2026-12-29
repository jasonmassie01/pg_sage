package notify

import (
	"strings"
	"testing"
	"time"
)

// An info trigger can really be delivered before quiet hours. A warning on
// the same finding then replaces its severity without replacing its receipt.
// The unsent and prior controls distinguish due times from actual deliveries.
func TestDeliveryJoinQuietPromotion(t *testing.T) {
	for _, store := range []string{"memory", "postgres"} {
		for _, category := range []string{"table_bloat", "upgrade_readiness"} {
			for _, mode := range []string{"sent", "pending", "prior"} {
				t.Run(store+"/"+category+"/"+mode, func(t *testing.T) {
					f := leaseCatalog(t, store)
					setReturnQuietRepeats(t, f, 0, 0)
					calls := 0
					if mode == "prior" {
						priorJoinReceipt(t, f, category)
						calls = 2
					}
					f.clock.now = time.Date(2026, 12, 23, 21, 50, 0, 0, time.UTC)
					first := openJoinInfo(t, f, category)
					if mode == "sent" {
						calls++
						requireReturnDrain(t, f, DrainResult{Sent: 1}, calls)
						if f.sink.calls[0].Event.Severity != "info" {
							t.Fatal("recipient did not receive the initial info finding")
						}
					}
					f.clock.Advance(15 * time.Minute)
					warning := first
					setJoinSeverity(t, f, &warning, "warning")
					f.submit(t, warning)
					requireReturnDrain(t, f, DrainResult{}, calls)
					f.clock.Advance(5 * time.Minute)
					close := resolveJoinInfo(t, f, warning)
					checkJoinQuietResult(t, f, close, calls, mode == "sent")
				})
			}
		}
	}
}

func openJoinInfo(t *testing.T, f *subscriptionCatalog, category string) Event {
	t.Helper()
	e := ordinaryJoinOpening("crossing", "info")
	if category == "upgrade_readiness" {
		e, _ = joinUpgrade(t, f)
		setJoinSeverity(t, f, &e, "info")
	}
	f.submit(t, e)
	return e
}

func setJoinSeverity(t *testing.T, f *subscriptionCatalog, e *Event, severity string) {
	t.Helper()
	e.Severity = severity
	if e.Data["category"] == "upgrade_readiness" {
		const update = `UPDATE sage.findings SET severity=$2 WHERE id::text=$1
			AND category='upgrade_readiness' AND status='open'`
		tag, err := f.db.Exec(t.Context(), update, e.Data["finding_id"], severity)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("set upgrade severity to %s: %v, %v", severity, tag, err)
		}
	}
}

func resolveJoinInfo(t *testing.T, f *subscriptionCatalog, e Event) Event {
	t.Helper()
	if e.Data["category"] == "upgrade_readiness" {
		resolveJoinUpgrade(t, f, e)
	}
	return currentReturnClose(e)
}

func priorJoinReceipt(t *testing.T, f *subscriptionCatalog, category string) {
	t.Helper()
	first := openJoinInfo(t, f, category)
	requireReturnDrain(t, f, DrainResult{Sent: 1}, 1)
	f.clock.Advance(time.Minute)
	f.submit(t, resolveJoinInfo(t, f, first))
	requireReturnDrain(t, f, DrainResult{Sent: 1}, 2)
	if !f.sink.calls[1].Event.Resolve {
		t.Fatal("prior receipt must already have its own recovery")
	}
}

func checkJoinQuietResult(t *testing.T, f *subscriptionCatalog, close Event, calls int, owed bool) {
	t.Helper()
	restartChannelClock(t, f)
	if !owed {
		requireNoJoinedDelivery(t, f, close)
		f.clock.Advance(10 * time.Hour)
		requireReturnDrain(t, f, DrainResult{}, calls)
		return
	}
	f.submit(t, close)
	requireReturnDrain(t, f, DrainResult{}, calls)
	restartChannelClock(t, f)
	requireNoJoinedDelivery(t, f, close)
	joinMorningRecovery(t, f, close)
	got := f.sink.calls[1]
	if got.Channel.ID != f.sink.calls[0].Channel.ID ||
		strings.Contains(got.Event.Body, "ended before the earlier message") {
		t.Fatalf("wrong recovery for a delivered opening: %+v", got.Event)
	}
	requireNoJoinedDelivery(t, f, close)
	requireReturnDrain(t, f, DrainResult{}, 2)
}

func requireNoJoinedDelivery(t *testing.T, f *subscriptionCatalog, close Event) {
	t.Helper()
	got, err := f.d.Submit(t.Context(), close)
	if err != nil || got.Enqueued+got.Delivered+got.Refused+got.Failed != 0 {
		t.Fatalf("unowed or repeated recovery was accepted: %+v, %v", got, err)
	}
}

// The disconnected fixture changes only the measured severity. The source
// commits a resolution while the critical escalation is still waiting for its
// first claim. The durable closure relay submits the stamped close later.
func TestDeliveryJoinSubscriptionPromotion(t *testing.T) {
	for _, store := range []string{"memory", "postgres"} {
		for _, mode := range []string{"sent", "pending"} {
			t.Run(store+"/"+mode, func(t *testing.T) {
				f := leaseCatalog(t, store)
				warning := returnGuardOpening(t, f, true)
				calls := 0
				if mode == "sent" {
					calls++
					requireReturnDrain(t, f, DrainResult{Sent: 1}, 1)
					if f.sink.calls[0].Event.Severity != "warning" {
						t.Fatal("expected the initial warning")
					}
				}
				f.clock.Advance(5 * time.Minute)
				f.change(t, `UPDATE sage.findings SET severity='critical'
					WHERE object_identifier=$1`)
				page := returnGuardOpening(t, f, false)
				if page.Data["finding_created_at"] != warning.Data["finding_created_at"] ||
					page.Data["finding_id"] != warning.Data["finding_id"] {
					t.Fatal("escalation must belong to the same finding")
				}
				f.change(t, finishWarning)
				requireReturnDrain(t, f, DrainResult{Cancelled: 1}, calls)
				restartChannelClock(t, f)
				close := currentReturnClose(page)
				if mode == "sent" {
					f.submit(t, close)
					requireReturnDrain(t, f, DrainResult{Sent: 1}, 2)
					checkJoinRecovery(t, f, close)
					calls++
				}
				requireNoJoinedDelivery(t, f, close)
				f.clock.Advance(time.Hour)
				requireReturnDrain(t, f, DrainResult{}, calls)
			})
		}
	}
}

// A was acknowledged by the source. B has the same subscriber and finding ID
// but a different creation stamp. No new opening for A is submitted on return.
// The receiver added only for B must never see a recovery for A.
func TestDeliveryJoinReturnedRecovery(t *testing.T) {
	for _, store := range []string{"memory", "postgres"} {
		for _, mode := range []string{"sent", "pending", "prior"} {
			t.Run(store+"/"+mode, func(t *testing.T) {
				f := leaseCatalog(t, store)
				f.clock.now = time.Date(2026, 12, 23, 21, 40, 0, 0, time.UTC)
				first := returnGuardOpening(t, f, true)
				calls := 0
				if mode != "pending" {
					calls++
					requireReturnDrain(t, f, DrainResult{Sent: 1}, calls)
				}
				if mode == "prior" {
					calls++
					f.submit(t, currentReturnClose(first))
					requireReturnDrain(t, f, DrainResult{Sent: 1}, calls)
				}
				f.clock.Advance(21 * time.Minute)
				withdrawJoinReplacement(t, f, calls)
				f.clock.Advance(5 * time.Minute)
				f.change(t, `UPDATE sage.findings SET created_at=created_at+interval '1 hour',
					status='resolved',resolved_at=clock_timestamp() WHERE object_identifier=$1`)
				checkJoinQuietResult(t, f, currentReturnClose(first), calls, mode == "sent")
			})
		}
	}
}

func withdrawJoinReplacement(t *testing.T, f *subscriptionCatalog, calls int) {
	t.Helper()
	if m, ok := f.d.outbox.(*MemoryStore); ok {
		id := m.AddChannel(Channel{Type: "teams", Enabled: true, Name: "later"})
		m.AddRule(Rule{Event: "finding_opened", ChannelID: id, Enabled: true, MinSeverity: "info"})
	} else {
		localSubscriptionRoute(t, f, "later", "finding_opened")
	}
	f.change(t, `UPDATE sage.findings SET created_at=created_at-interval '1 hour'
		WHERE object_identifier=$1`)
	b := FindingOpenedEvent("other", "", "orders", "subscription_errors", f.key, "warning")
	identifySubscriptionEpisode(t, f, b)
	got, err := f.d.Submit(t.Context(), b)
	if err != nil || got != (DispatchResult{Enqueued: 2}) {
		t.Fatalf("queue two quiet warnings: %+v, %v", got, err)
	}
	requireReturnDrain(t, f, DrainResult{}, calls)
	f.clock.Advance(5 * time.Minute)
	f.change(t, finishWarning)
	got, err = f.d.Submit(t.Context(), currentReturnClose(b))
	if err != nil || got != (DispatchResult{Suppressed: 2}) {
		t.Fatalf("withdraw two unseen warnings: %+v, %v", got, err)
	}
	requireReturnDrain(t, f, DrainResult{}, calls)
}
