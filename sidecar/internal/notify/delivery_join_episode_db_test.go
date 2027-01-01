package notify

import (
	"context"
	"maps"
	"testing"
	"time"
)

// A and B share an alias, display key and finding ID. They differ only by
// creation stamp. Only A's original receiver was present when A was sent.
// A's source has acknowledged that opening and will submit only a close.
func TestDeliveryJoinOtherEpisode(t *testing.T) {
	for _, store := range []string{"memory", "postgres"} {
		for _, category := range []string{"subscription", "upgrade"} {
			for _, mode := range []string{"open", "closed", "prior"} {
				t.Run(store+"/"+category+"/"+mode, func(t *testing.T) {
					f := leaseCatalog(t, store)
					a := firstJoinEpisode(t, f, category)
					if mode == "prior" {
						setJoinSource(t, f, a, false)
						f.submit(t, currentReturnClose(a))
						requireReturnDrain(t, f, DrainResult{Sent: 1}, 2)
					}
					b, channels := secondJoinEpisode(t, f, a)
					if mode == "closed" {
						closeSecondEpisode(t, f, b)
					}
					f.clock.Advance(time.Minute)
					setJoinSource(t, f, a, false)
					restartChannelClock(t, f)
					returnOnlyClose(t, f, a, mode != "prior")
					checkSecondRoutes(t, f, channels, b, mode != "closed")
					if mode != "closed" {
						closeSecondEpisode(t, f, b)
					}
					calls := f.sink.callCount()
					requireNoJoinedDelivery(t, f, currentReturnClose(b))
					requireNoJoinedDelivery(t, f, currentReturnClose(a))
					f.clock.Advance(time.Hour)
					requireReturnDrain(t, f, DrainResult{}, calls)
				})
			}
		}
	}
}

func firstJoinEpisode(t *testing.T, f *subscriptionCatalog, category string) Event {
	t.Helper()
	var a Event
	if category == "upgrade" {
		a, _ = joinUpgrade(t, f)
		f.submit(t, a)
	} else {
		a = returnGuardOpening(t, f, true)
	}
	requireReturnDrain(t, f, DrainResult{Sent: 1}, 1)
	return a
}

func setJoinSource(t *testing.T, f *subscriptionCatalog, e Event, open bool) {
	t.Helper()
	at, err := time.Parse(time.RFC3339Nano, e.Data["finding_created_at"].(string))
	if err != nil {
		t.Fatal(err)
	}
	const change = `UPDATE sage.findings SET created_at=$1,
		status=CASE WHEN $2 THEN 'open' ELSE 'resolved' END,
		resolved_at=CASE WHEN $2 THEN NULL ELSE clock_timestamp() END
		WHERE id::text=$3 AND category=$4 AND object_identifier=$5`
	tag, err := f.db.Exec(t.Context(), change, at, open, e.Data["finding_id"],
		e.Data["category"], e.Data["object"])
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("activate local finding %v: %v, %v", at, tag, err)
	}
}

func secondJoinEpisode(t *testing.T, f *subscriptionCatalog, a Event) (Event, []int) {
	t.Helper()
	first := f.sink.calls[0].Channel.ID
	var second int
	if m, ok := f.d.outbox.(*MemoryStore); ok {
		second = m.AddChannel(Channel{Type: "teams", Enabled: true, Name: "B only"})
		m.AddRule(Rule{Event: a.Type, ChannelID: second, Enabled: true, MinSeverity: "info"})
	} else {
		second = localSubscriptionRoute(t, f, "B only", a.Type)
	}
	at, err := time.Parse(time.RFC3339Nano, a.Data["finding_created_at"].(string))
	if err != nil {
		t.Fatal(err)
	}
	b := a
	b.Data = maps.Clone(a.Data)
	b.Data["finding_created_at"] = at.Add(-time.Hour).Format(time.RFC3339Nano)
	setJoinSource(t, f, b, true)
	f.clock.Advance(40 * time.Minute)
	restartChannelClock(t, f)
	prior := f.sink.callCount()
	got, err := f.d.Submit(t.Context(), b)
	if err != nil || got != (DispatchResult{Enqueued: 2}) {
		t.Fatalf("second episode should reach both recipients: %+v, %v", got, err)
	}
	requireReturnDrain(t, f, DrainResult{Sent: 2}, prior+2)
	found := make(map[int]bool)
	for _, call := range f.sink.calls[prior:] {
		found[call.Channel.ID] = true
	}
	if !found[first] || !found[second] || first == second {
		t.Fatalf("second episode reached the wrong receivers: %v", found)
	}
	return b, []int{first, second}
}

func closeSecondEpisode(t *testing.T, f *subscriptionCatalog, b Event) {
	t.Helper()
	setJoinSource(t, f, b, false)
	restartChannelClock(t, f)
	calls := f.sink.callCount()
	got, err := f.d.Submit(t.Context(), currentReturnClose(b))
	if err != nil || got != (DispatchResult{Enqueued: 2}) {
		t.Fatalf("expected both B recoveries: %+v, %v", got, err)
	}
	requireReturnDrain(t, f, DrainResult{Sent: 2}, calls+2)
	for _, call := range f.sink.calls[calls:] {
		data := call.Event.Data
		if !call.Event.Resolve || data["finding_created_at"] != b.Data["finding_created_at"] {
			t.Fatalf("wrong B recovery: %+v", call.Event)
		}
	}
}

func checkSecondRoutes(t *testing.T, f *subscriptionCatalog, channels []int, b Event, open bool) {
	t.Helper()
	for _, id := range channels {
		key := StateKey{Database: "orders", DedupKey: b.DedupKey, ChannelID: id}
		var state *NotifyState
		queued, err := f.d.outbox.Schedule(t.Context(), key, func(cur *NotifyState) ScheduleStep {
			state = cur
			return ScheduleStep{}
		})
		if err != nil || queued || state == nil || state.Open != open {
			t.Fatalf("B's route changed on channel %d: %+v, %v", id, state, err)
		}
		e, err := decodeEvent(state.Payload)
		if err != nil || e.Data["finding_created_at"] != b.Data["finding_created_at"] ||
			e.Data["finding_id"] != b.Data["finding_id"] {
			t.Fatalf("B no longer owns channel %d: %+v, %v", id, e, err)
		}
	}
}

func returnOnlyClose(t *testing.T, f *subscriptionCatalog, a Event, owed bool) {
	t.Helper()
	prior := f.sink.callCount()
	close := currentReturnClose(a)
	queued := concurrentJoinClose(t, f, a)
	want := 0
	if owed {
		want = 1
	}
	if queued != want {
		t.Fatalf("two workers queued %d A recoveries, want %d", queued, want)
	}
	restartChannelClock(t, f)
	requireNoJoinedDelivery(t, f, close)
	requireReturnDrain(t, f, DrainResult{Sent: want}, prior+want)
	if owed {
		call := f.sink.calls[prior]
		if !call.Event.Resolve || call.Channel.ID != f.sink.calls[0].Channel.ID ||
			call.Event.Data["finding_created_at"] != a.Data["finding_created_at"] ||
			call.Event.Data["finding_id"] != a.Data["finding_id"] {
			t.Fatalf("wrong A recovery or recipient: %+v", call.Event)
		}
	}
	requireNoJoinedDelivery(t, f, close)
	requireReturnDrain(t, f, DrainResult{}, prior+want)
}

func concurrentJoinClose(t *testing.T, f *subscriptionCatalog, a Event) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	first := f.d
	restartChannelClock(t, f)
	type result struct {
		res DispatchResult
		err error
	}
	done := make(chan result, 2)
	start := make(chan struct{})
	for _, worker := range []*Dispatcher{first, f.d} {
		go func(d *Dispatcher) {
			<-start
			res, err := d.Submit(ctx, currentReturnClose(a))
			done <- result{res, err}
		}(worker)
	}
	close(start)
	var queued int
	for range 2 {
		select {
		case r := <-done:
			if r.err != nil || r.res.Failed+r.res.Refused+r.res.Delivered != 0 {
				t.Errorf("submit duplicate receipt: %+v, %v", r.res, r.err)
			}
			queued += r.res.Enqueued
		case <-ctx.Done():
			t.Fatal("concurrent recoveries did not complete")
		}
	}
	return queued
}

// A's opening was already acknowledged. A fresh review alone must restore
// a cancelled 429 retry. No opening notice is resubmitted on the return.
func TestDeliveryJoinReminderReturn(t *testing.T) {
	for _, store := range []string{"memory", "postgres"} {
		for _, mode := range []string{"retry", "cleared"} {
			t.Run(store+"/"+mode, func(t *testing.T) {
				f := leaseCatalog(t, store)
				setReturnRepeats(t, f)
				a := returnGuardOpening(t, f, false)
				requireReturnDrain(t, f, DrainResult{Sent: 1}, 1)
				f.clock.Advance(5 * time.Minute)
				row := attemptFirstReminder(t, f, true)
				nextReturnEpisode(t, f, false)
				requireReturnDrain(t, f, DrainResult{Sent: 1}, 3)
				f.clock.Advance(30 * time.Second)
				if mode == "cleared" {
					setJoinSource(t, f, a, false)
					restartChannelClock(t, f)
					f.submit(t, currentReturnClose(a))
					requireReturnDrain(t, f, DrainResult{Sent: 1}, 4)
					if !f.sink.calls[3].Event.Resolve {
						t.Fatal("expected a recovery, not a reminder")
					}
					f.clock.Advance(11 * time.Minute)
					requireReturnDrain(t, f, DrainResult{}, 4)
					return
				}
				restoreReturnEpisode(t, f, a)
				setReturnRepeats(t, f)
				resumeReturnGuard(t, f, a)
				checkReturnRows(t, f, row, "pending", 1)
				deadline := row.NextAttemptAt.Add(10 * time.Minute)
				requireRetryAt(t, f, row, deadline, 3)
				requireReminderCapture(t, f, 3)
				requireNextReminder(t, f, 5*time.Minute, 4)
			})
		}
	}
}
