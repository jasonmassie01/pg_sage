package executor

import (
	"strings"
	"testing"
	"time"
)

// exec-binding-01: a proposal expires a day after it is queued, but its
// next window may open days later (weekdays 01:00, a Friday proposal).
// The approval scheduled for that window must still run when the window
// opens, not fail as an expired (formerly "backend signal") approval.
func TestScheduleApproval_WindowAfterExpiry(t *testing.T) {
	fx := newScheduleFixture(t, staffedUTC())
	// The proposal expires in an hour; the planned window opens days later.
	fx.setQueue(t, fx.queued.ID, `expires_at = now() + interval '1 hour'`)
	got := fx.schedule(t)
	row := fx.row(t)
	if row.Status != "scheduled" || row.WindowClosesAt == nil {
		t.Fatalf("row = %+v, want scheduled with its window", row)
	}
	if row.ExpiresAt.Before(got.Start.ClosesAt) {
		t.Fatalf("expires_at %s precedes the window close %s: the approval would "+
			"expire before it can run", row.ExpiresAt, got.Start.ClosesAt)
	}
	// Advance to the opening: shift the schedule and the expiry together,
	// as the passage of time would.
	fx.setQueue(t, fx.queued.ID, `
		expires_at = expires_at - (run_after - (now() - interval '1 minute')),
		window_closes_at = window_closes_at - (run_after - (now() - interval '1 minute')),
		run_after = now() - interval '1 minute'`)
	fx.clock.insideWindow()
	if n := fx.exec.RunScheduledApprovals(fx.ctx); n != 1 {
		t.Fatalf("ran %d at the window opening, want 1; row=%+v events:\n%s", n,
			fx.row(t), fx.eventSubjects())
	}
	row = fx.row(t)
	if row.Status != "executed" || row.ActionLogID == nil {
		t.Fatalf("row = %+v, want executed", row)
	}
	events := fx.eventSubjects()
	if strings.Contains(events, "backend signal") || strings.Contains(events, "failed") {
		t.Fatalf("scheduled run reported a failure; events:\n%s", events)
	}
}

// A window whose close is unknown (beyond the planning scan) is returned
// to pending a day after it opens; the expiry covers that day.
func TestScheduleApproval_ExpiryCoversUnknownClose(t *testing.T) {
	fx := newScheduleFixture(t, staffedUTC())
	fx.setQueue(t, fx.queued.ID, `expires_at = now() + interval '1 hour'`)
	got := fx.schedule(t)
	// Reschedule the same row as Schedule would with no known close.
	fx.setQueue(t, fx.queued.ID, `status = 'pending', run_after = NULL,
		window_closes_at = NULL, scheduled_by = NULL, scheduled_at = NULL,
		expires_at = now() + interval '1 hour'`)
	scheduled, err := fx.queue.Schedule(fx.ctx, fx.queued.ID, scheduleApprover, "",
		got.Start.At, nil)
	if err != nil {
		t.Fatalf("Schedule without a close: %v", err)
	}
	if want := got.Start.At.Add(24 * time.Hour); scheduled.ExpiresAt.Before(want) {
		t.Fatalf("expires_at = %s, want at least %s (a day after the opening)",
			scheduled.ExpiresAt, want)
	}
}
