package notify

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// A single local receiver with clock control. Rebuild the worker across
// the reopen. Job-level duplicate drains exercise concurrency separately.
func TestQuietCriticalReopen(t *testing.T) {
	for _, seen := range []bool{false, true} {
		t.Run(fmt.Sprintf("seen=%v", seen), func(t *testing.T) {
			o, seq := newOutboxDB(t, 200)
			insertTestRule(t, o.pool, o.ch, "finding_resolved", "info", true)
			setRecipientWindow(t, o, "22:00", "07:00", "UTC")
			worker := o.dispatcher(t)
			worker.SetAlertPolicy(testPolicy(t, "22:00", "07:00"))
			o.clock.now = jumpUTC(t, "03-10 21:30")
			if !seen {
				o.clock.Advance(35 * time.Minute)
			}
			first := FindingOpenedEvent("first", "slow", "orders", "bloat", "public.t", "warning")
			submitQuietChange(t, worker, first, false)
			if seen {
				checkQuietDrain(t, worker, 1)
			} else {
				checkQuietDrain(t, worker, 0)
			}
			o.clock.now = jumpUTC(t, "03-10 22:10")
			close := FindingResolvedEvent("first", "orders", "bloat", "public.t", "warning")
			submitQuietChange(t, worker, close, !seen)
			checkQuietDrain(t, worker, 0)
			o.clock.Advance(5 * time.Minute)
			d := o.dispatcher(t)
			d.SetAlertPolicy(testPolicy(t, "22:00", "07:00"))
			next := FindingOpenedEvent("urgent", "now", "orders", "bloat", "public.t", "critical")
			submitQuietChange(t, d, next, false)
			checkPageAfterQuiet(t, d, o, seq, seen)
		})
	}
}

func submitQuietChange(t *testing.T, d *Dispatcher, e Event, suppressed bool) {
	t.Helper()
	r, err := d.Submit(t.Context(), e)
	if err != nil || r.Refused != 0 || r.Enqueued+r.Suppressed != 1 ||
		(r.Suppressed == 1) != suppressed {
		t.Fatalf("submit %q: %+v, %v", e.Subject, r, err)
	}
}

func checkPageAfterQuiet(t *testing.T, d *Dispatcher, o *outboxDB, seq *statusSeq, seen bool) {
	t.Helper()
	for i := 0; i < 3; i++ {
		r, err := d.DrainOutbox(t.Context())
		if err != nil || r.Retried+r.Failed+r.Reminders != 0 {
			t.Fatalf("drain %d: %+v %v", i, r, err)
		}
	}
	hits, ok := seq.counts()
	var bodies []string
	for _, body := range seq.bodies {
		text, _ := body["text"].(string)
		bodies = append(bodies, text)
	}
	msg := strings.Join(bodies, "\n")
	if hits != ok || hits < 1 || strings.Count(msg, "urgent") != 1 ||
		!strings.Contains(bodies[hits-1], "urgent") {
		t.Fatalf("missing immediate critical delivery, receiver got %q", bodies)
	}
	if seen != strings.Contains(msg, "Resolved: first") || !seen && hits != 1 {
		t.Errorf("wrong recovery context: %q", bodies)
	}
	const pending = "SELECT count(*) FROM sage.notification_outbox " +
		"WHERE channel_id=$1 AND status IN ('pending','sending')"
	if n := o.count(t, pending); n != 0 {
		t.Fatalf("%d obsolete rows left for morning", n)
	}
}
