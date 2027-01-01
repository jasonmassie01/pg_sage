package notify

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestSubscriptionChannelReturnReceipt(t *testing.T) {
	for _, backend := range []string{"postgres", "memory"} {
		for _, mode := range []string{"receipt", "withdrawn", "quiet_expiry", "two_pending"} {
			t.Run(backend+"/"+mode, func(t *testing.T) {
				f := newSubscriptionCatalog(t)
				if backend == "postgres" {
					durableSubscriptionClock(t, f)
				}
				f.clock.now = time.Date(2026, 12, 23, 6, 0, 0, 0, time.UTC)
				restartChannelClock(t, f)
				switch mode {
				case "receipt":
					checkLateReceipt(t, f, backend == "postgres")
				case "withdrawn":
					checkUnseenWarning(t, f)
				case "quiet_expiry":
					checkDeferredExpiry(t, f)
				case "two_pending":
					checkOverlappingRetry(t, f)
				}
			})
		}
	}
}

// Keep the same real catalog identity. Only the episode timestamp and
// severity model the original and replacement cluster findings.
func nextReturnEpisode(t *testing.T, f *subscriptionCatalog, warning bool) Event {
	t.Helper()
	f.change(t, `UPDATE sage.findings
		SET created_at=created_at-interval '1 hour',severity='critical'
		WHERE object_identifier=$1`)
	return returnGuardOpening(t, f, warning)
}

func restoreReturnEpisode(t *testing.T, f *subscriptionCatalog, e Event) {
	t.Helper()
	at, err := time.Parse(time.RFC3339Nano, e.Data["finding_created_at"].(string))
	if err != nil {
		t.Fatal(err)
	}
	tag, err := f.db.Exec(t.Context(), `UPDATE sage.findings SET created_at=$2,severity=$3,
		status='open',resolved_at=NULL WHERE object_identifier=$1`, f.key, at, e.Severity)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("restore previous finding: %v %v", tag, err)
	}
	restartChannelClock(t, f)
	resumeReturnGuard(t, f, e)
}

func claimReturnOpening(t *testing.T, f *subscriptionCatalog) OutboxEntry {
	t.Helper()
	rows, err := f.d.outbox.ClaimDue(t.Context(), f.clock.Now(), 1)
	if err != nil || len(rows) != 1 || rows[0].Status != "sending" {
		t.Fatalf("claim local opening: %d rows, %v", len(rows), err)
	}
	return rows[0]
}

// Worker 1 has delivered A. Before it records success, a second lease
// observes the new B and cancels A. The original success is authoritative.
func checkLateReceipt(t *testing.T, f *subscriptionCatalog, postgres bool) {
	t.Helper()
	a := returnGuardOpening(t, f, false)
	first := claimReturnOpening(t, f)
	f.d.RegisterSender(replaceAfterCapture{f.sink, func() {
		f.d.RegisterSender(f.sink)
		nextReturnEpisode(t, f, false)
		f.clock.Advance(outboxLease + time.Second)
		// Memory has no expired-lease scan. Apply the same stale decision
		// to its still-claimed row, before the first receipt commits.
		second := first
		if postgres {
			second = claimReturnOpening(t, f)
			if second.ID != first.ID || !second.claimedUntil.After(first.claimedUntil) {
				t.Fatal("expected a new lease on the same durable row")
			}
		}
		if got := f.d.attempt(t.Context(), second, f.clock.Now()); got != "cancelled" {
			t.Fatalf("replacement did not cancel the returning claim: %q", got)
		}
		checkReturnRows(t, f, first, "cancelled", 1)
		checkReceiptMarker(t, f, first, 1)
	}})
	if got := f.d.attempt(t.Context(), first, f.clock.Now()); got != "sent" {
		t.Fatalf("accepted opening returned %q", got)
	}
	checkReturnRows(t, f, first, "sent", 1)
	checkReceiptMarker(t, f, first, 0)
	requireReturnDrain(t, f, DrainResult{Sent: 1}, 2)
	restoreReturnEpisode(t, f, a)
	requireReturnDrain(t, f, DrainResult{}, 2)
	checkReturnRows(t, f, OutboxEntry{DedupKey: first.DedupKey}, "sent", 2)
}

func checkReceiptMarker(t *testing.T, f *subscriptionCatalog, row OutboxEntry, want int) {
	t.Helper()
	key := StateKey{Database: row.Database, DedupKey: row.DedupKey, ChannelID: row.ChannelID}
	var payload []byte
	_, err := f.d.outbox.Schedule(t.Context(), key, func(st *NotifyState) ScheduleStep {
		if st != nil && st.Open {
			payload = st.Payload
		}
		return ScheduleStep{}
	})
	if err != nil {
		t.Fatal(err)
	}
	var state struct {
		Interrupted []json.RawMessage `json:"interrupted_subscriptions"`
	}
	if err := json.Unmarshal(payload, &state); err != nil {
		t.Fatal(err)
	}
	if n := len(state.Interrupted); n != want {
		t.Errorf("stored route has %d interrupted openings, want %d", n, want)
	}
}

func checkReturnRows(t *testing.T, f *subscriptionCatalog, row OutboxEntry,
	status string, want int) {
	t.Helper()
	var n int
	if m, ok := f.d.outbox.(*MemoryStore); ok {
		for _, e := range m.Outbox() {
			if e.DedupKey == row.DedupKey && e.Status == status && (row.ID == 0 || e.ID == row.ID) {
				n++
			}
		}
	} else {
		err := f.db.QueryRow(t.Context(), `SELECT count(*) FROM sage.notification_outbox
			WHERE dedup_key=$1 AND status=$2 AND ($3::bigint=0 OR id=$3)`,
			row.DedupKey, status, row.ID).Scan(&n)
		if err != nil {
			t.Fatal(err)
		}
	}
	if n != want {
		t.Fatalf("found %d %s rows for entry %d, want %d", n, status, row.ID, want)
	}
}

func checkUnseenWarning(t *testing.T, f *subscriptionCatalog) {
	t.Helper()
	critical := returnGuardOpening(t, f, false)
	warning := nextReturnEpisode(t, f, true)
	nextReturnEpisode(t, f, false)
	requireReturnDrain(t, f, DrainResult{Sent: 1}, 1)
	f.clock.Advance(19 * time.Hour) // A's return at 01:00, still quiet.
	restoreReturnEpisode(t, f, warning)
	checkReturnRows(t, f, OutboxEntry{DedupKey: warning.DedupKey}, "pending", 1)
	requireReturnDrain(t, f, DrainResult{}, 1)
	f.clock.Advance(time.Minute)
	f.change(t, finishWarning)
	closure := aliasClosure(warning)
	closure.Severity = "warning"
	got, err := f.d.Submit(t.Context(), closure)
	if err != nil || got != (DispatchResult{Suppressed: 1}) {
		t.Fatalf("closing an unseen warning: %+v %v", got, err)
	}
	checkReturnRows(t, f, OutboxEntry{DedupKey: warning.DedupKey}, "pending", 0)
	f.clock.Advance(time.Minute)
	restoreReturnEpisode(t, f, critical)
	requireReturnOpening(t, f, critical, 1)
}

func checkDeferredExpiry(t *testing.T, f *subscriptionCatalog) {
	t.Helper()
	warning := returnGuardOpening(t, f, true)
	nextReturnEpisode(t, f, false)
	requireReturnDrain(t, f, DrainResult{Sent: 1}, 1)
	f.clock.Advance(23 * time.Hour)
	restoreReturnEpisode(t, f, warning)
	requireReturnDrain(t, f, DrainResult{}, 1)
	f.clock.Advance(2 * time.Hour)
	requireReturnDrain(t, f, DrainResult{Cancelled: 1}, 1)
	restoreReturnEpisode(t, f, warning)
	requireReturnDrain(t, f, DrainResult{}, 1)
}

type replaceDuringFailure struct {
	*mockSender
	replace func()
}

func (s replaceDuringFailure) Send(ctx context.Context, ch Channel, e Event) error {
	err := s.mockSender.Send(ctx, ch, e)
	s.replace()
	return err
}

func checkOverlappingRetry(t *testing.T, f *subscriptionCatalog) {
	t.Helper()
	critical := returnGuardOpening(t, f, false)
	first := claimReturnOpening(t, f)
	var warning Event
	f.sink.failNext = true
	f.d.RegisterSender(replaceDuringFailure{f.sink, func() {
		warning = nextReturnEpisode(t, f, true)
	}})
	if got := f.d.attempt(t.Context(), first, f.clock.Now()); got != "pending" {
		t.Fatalf("expected failed transport to be retried, got %q", got)
	}
	f.d.RegisterSender(f.sink)
	checkReturnRows(t, f, OutboxEntry{DedupKey: critical.DedupKey}, "pending", 2)
	nextReturnEpisode(t, f, false)
	checkReturnRows(t, f, OutboxEntry{DedupKey: critical.DedupKey}, "cancelled", 2)
	requireReturnDrain(t, f, DrainResult{Sent: 1}, 2)
	f.clock.Advance(time.Hour)
	for _, original := range []Event{critical, warning} {
		prior := f.sink.callCount()
		restoreReturnEpisode(t, f, original)
		if got := f.drain(t); got != (DrainResult{Sent: 1}) || f.sink.callCount() != prior+1 ||
			f.sink.calls[prior].Event.Severity != original.Severity {
			t.Errorf("lost %s opening, got %+v and %d calls", original.Severity, got, f.sink.callCount())
		}
	}
	requireReturnDrain(t, f, DrainResult{}, 4)
}
