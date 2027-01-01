package notify

import (
	"testing"
	"time"
)

// Use distinct stamped findings on a real disconnected catalog identity.
// Only the scheduler clock, severities and transport are synthetic.
func scheduledWarning(t *testing.T, f *subscriptionCatalog) Event {
	t.Helper()
	e := FindingOpenedEvent("rising errors", "", "orders", "subscription_errors", f.key, "warning")
	identifySubscriptionEpisode(t, f, e)
	f.submit(t, e)
	close := FindingResolvedEvent("rising errors", "orders", "subscription_errors", f.key, "warning")
	close.Data["finding_id"] = e.Data["finding_id"]
	close.Data["finding_created_at"] = e.Data["finding_created_at"]
	return close
}

const finishWarning = `UPDATE sage.findings SET status='resolved',resolved_at=now()
    WHERE object_identifier=$1 AND status='open'`

func firstOwedClose(t *testing.T, f *subscriptionCatalog, retry bool) Event {
	t.Helper()
	f.clock.now = time.Date(2026, 12, 23, 21, 40, 0, 0, time.UTC)
	restartChannelClock(t, f)
	f.change(t, `UPDATE sage.findings SET severity='warning',title='rising errors'
        WHERE object_identifier=$1`)
	first := scheduledWarning(t, f)
	if got := f.drain(t); got != (DrainResult{Sent: 1}) || f.sink.callCount() != 1 ||
		f.sink.calls[0].Event.Resolve || f.sink.calls[0].Event.Severity != "warning" {
		t.Fatalf("first warning was not delivered: %+v", got)
	}
	f.change(t, finishWarning)
	if retry {
		// Failure at 21:59:50 leaves a real transport retry due at 22:00:20.
		f.clock.Advance(19*time.Minute + 50*time.Second)
		f.sink.failNext = true
		f.submit(t, first)
		if got := f.drain(t); got != (DrainResult{Retried: 1}) || f.sink.callCount() != 2 ||
			!f.sink.calls[1].Event.Resolve {
			t.Fatalf("first closure did not enter backoff: %+v", got)
		}
		f.clock.Advance(11 * time.Second)
	} else {
		f.clock.Advance(21 * time.Minute)
		f.submit(t, first)
		if got := f.drain(t); got != (DrainResult{}) || f.sink.callCount() != 1 {
			t.Fatalf("first closure did not wait through quiet hours: %+v", got)
		}
		f.clock.Advance(4 * time.Minute)
	}
	return first
}

func withdrawSecondWarning(t *testing.T, f *subscriptionCatalog, first Event, retry bool) {
	t.Helper()
	f.change(t, `INSERT INTO sage.findings
        (category,severity,object_type,object_identifier,title,detail)
        SELECT category,severity,object_type,object_identifier,title,detail
        FROM sage.findings WHERE object_identifier=$1 AND status='resolved'`)
	close := scheduledWarning(t, f)
	if close.Data["finding_id"] == first.Data["finding_id"] {
		t.Fatal("second warning reused the first episode")
	}
	if retry {
		f.clock.Advance(4 * time.Second)
	} else {
		f.clock.Advance(5 * time.Minute)
	}
	f.change(t, finishWarning)
	got, err := f.d.Submit(t.Context(), close)
	if err != nil || got != (DispatchResult{Suppressed: 1}) {
		t.Fatalf("second unseen warning should close silently: %+v %v", got, err)
	}
	if retry {
		f.clock.Advance(5 * time.Second)
	} else {
		f.clock.Advance(5 * time.Minute)
	}
	restartChannelClock(t, f)
	if got := f.drain(t); got != (DrainResult{}) {
		t.Fatalf("unexpected delivery before the closure deadline: %+v", got)
	}
}

func nextCriticalAfterWarnings(t *testing.T, f *subscriptionCatalog) {
	t.Helper()
	f.change(t, `INSERT INTO sage.findings
        (category,severity,object_type,object_identifier,title,detail)
        SELECT category,'critical',object_type,object_identifier,'worker disabled',detail
        FROM sage.findings WHERE object_identifier=$1 AND status='resolved'
        ORDER BY id DESC LIMIT 1`)
	page := f.open()
	identifySubscriptionEpisode(t, f, page)
	f.submit(t, page)
	restartChannelClock(t, f)
}

func checkFirstOwedClose(t *testing.T, f *subscriptionCatalog, first Event, mode string) {
	t.Helper()
	index := 1
	var wait time.Duration
	switch mode {
	case "morning":
		wait = 8*time.Hour + 45*time.Minute // 22:15 to 07:00.
	case "critical":
		nextCriticalAfterWarnings(t, f)
	case "retry":
		nextCriticalAfterWarnings(t, f)
		index, wait = 2, 10*time.Second // 22:00:10 to 22:00:20.
	}
	if wait > 0 {
		f.clock.Advance(wait - time.Second)
		if got := f.drain(t); got != (DrainResult{}) || f.sink.callCount() != index {
			t.Fatalf("prior closure or critical released before deadline: %+v", got)
		}
		f.clock.Advance(time.Second)
	}
	if got := f.drain(t); got != (DrainResult{Sent: 1}) || f.sink.callCount() != index+1 {
		t.Fatalf("lost the first closure: %+v, calls=%d", got, f.sink.callCount())
	}
	e := f.sink.calls[index].Event
	if !e.Resolve || e.DedupKey != first.DedupKey || e.Severity != "warning" ||
		e.Data["finding_id"] != first.Data["finding_id"] ||
		e.Data["finding_created_at"] != first.Data["finding_created_at"] {
		t.Fatalf("expected the first episode's closure, got %+v", e)
	}
	if mode != "morning" {
		index++
		if got := f.drain(t); got != (DrainResult{Sent: 1}) || f.sink.callCount() != index+1 ||
			f.sink.calls[index].Event.Resolve || f.sink.calls[index].Event.Severity != "critical" {
			t.Fatalf("missing critical after the owed closure: %+v", got)
		}
	}
	f.clock.Advance(9 * time.Hour)
	if got := f.drain(t); got != (DrainResult{}) || f.sink.callCount() != index+1 {
		t.Fatalf("duplicate or cancelled warning escaped in daylight: %+v", got)
	}
}

func TestSubscriptionChannelTwoWarnings(t *testing.T) {
	for _, backend := range []string{"postgres", "memory"} {
		for _, mode := range []string{"morning", "critical", "retry"} {
			t.Run(backend+"/"+mode, func(t *testing.T) {
				f := newSubscriptionCatalog(t)
				if backend == "postgres" {
					durableSubscriptionClock(t, f)
				}
				first := firstOwedClose(t, f, mode == "retry")
				withdrawSecondWarning(t, f, first, mode == "retry")
				checkFirstOwedClose(t, f, first, mode)
			})
		}
	}
}
