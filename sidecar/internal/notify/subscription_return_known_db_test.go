package notify

import (
	"errors"
	"testing"
	"time"
)

// An accepted control row can outlive an unacknowledged source notice.
// Replay the ordinary notice after its 30-second lease, before the return scan.
func TestSubscriptionChannelReturnKnown(t *testing.T) {
	for _, kind := range []string{"memory", "postgres"} {
		for _, mode := range []string{"sent", "sending", "new_id", "new_start", "escalation"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				f := leaseCatalog(t, kind)
				if mode == "sent" || mode == "sending" {
					checkKnownReturn(t, f, mode == "sending")
					return
				}
				checkDifferentReturn(t, f, mode)
			})
		}
	}
}

func checkKnownReturn(t *testing.T, f *subscriptionCatalog, sending bool) {
	t.Helper()
	a := returnGuardOpening(t, f, false)
	first := claimReturnOpening(t, f)
	worker, start := f.d, f.clock.Now()
	want := 1
	replay := func() {
		nextReturnEpisode(t, f, false)
		if !sending {
			want++
			requireReturnDrain(t, f, DrainResult{Sent: 1}, want)
		}
		f.clock.Advance(30 * time.Second)
		replayOriginalNotice(t, f, a)
	}
	if sending {
		worker.RegisterSender(delayedReturnSender{mockSender: f.sink, pause: replay})
	}
	if got := worker.attempt(t.Context(), first, start); got != "sent" {
		t.Fatalf("first delivery returned %q", got)
	}
	checkReturnRows(t, f, first, "sent", 1)
	if !sending {
		replay()
	}
	requireReturnDrain(t, f, DrainResult{}, want)
	checkReturnRows(t, f, OutboxEntry{DedupKey: a.DedupKey}, "sent", want)
	checkReturnRows(t, f, OutboxEntry{DedupKey: a.DedupKey}, "pending", 0)
	restartChannelClock(t, f)
	resumeReturnGuard(t, f, a)
	requireReturnDrain(t, f, DrainResult{}, want)
	finishAliasEpisode(t, f, a, want-1)
}

func replayOriginalNotice(t *testing.T, f *subscriptionCatalog, a Event) {
	t.Helper()
	tag, err := f.db.Exec(t.Context(), `UPDATE sage.findings
		SET created_at=created_at+interval '1 hour',severity=$2
		WHERE object_identifier=$1`, f.key, a.Severity)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("restore original observation: %v %v", tag, err)
	}
	restartChannelClock(t, f)
	current := f.open()
	current.Severity = a.Severity
	identifySubscriptionEpisode(t, f, current)
	for _, key := range []string{"finding_id", "finding_created_at"} {
		if a.Data[key] != current.Data[key] {
			t.Fatalf("changed original %s", key)
		}
	}
	result, out, err := f.d.SubmitWithOutcomes(t.Context(), a)
	if err != nil || result.Enqueued+result.Suppressed != 1 || len(out) != 1 ||
		(out[0].Status != OutcomeHeld && out[0].Status != OutcomeQueued) {
		t.Fatalf("source replay lacks one accepted route: %+v %+v %v", result, out, err)
	}
	resumeReturnGuard(t, f, a)
}

func checkDifferentReturn(t *testing.T, f *subscriptionCatalog, mode string) {
	t.Helper()
	a := returnGuardOpening(t, f, mode == "escalation")
	requireReturnDrain(t, f, DrainResult{Sent: 1}, 1)
	nextReturnEpisode(t, f, false)
	requireReturnDrain(t, f, DrainResult{Sent: 1}, 2)
	f.clock.Advance(30 * time.Second)
	switch mode {
	case "new_id":
		f.change(t, `UPDATE sage.findings SET created_at=created_at+interval '1 hour',
			id=DEFAULT WHERE object_identifier=$1`)
	case "new_start":
		f.change(t, `UPDATE sage.findings SET created_at=created_at+interval '30 minutes'
			WHERE object_identifier=$1`)
	case "escalation":
		f.change(t, `UPDATE sage.findings SET created_at=created_at+interval '1 hour'
			WHERE object_identifier=$1`)
	}
	restartChannelClock(t, f)
	next := f.open()
	identifySubscriptionEpisode(t, f, next)
	sameID := a.Data["finding_id"] == next.Data["finding_id"]
	sameTime := a.Data["finding_created_at"] == next.Data["finding_created_at"]
	if sameID == (mode == "new_id") || sameTime == (mode == "new_start") ||
		(a.Severity == next.Severity) == (mode == "escalation") {
		t.Fatal("fixture must change just one part of the original delivery identity")
	}
	f.submit(t, next)
	checkAliasOpening(t, f, 2)
	finishAliasEpisode(t, f, next, 2)
}

func TestSubscriptionChannelReturnLifetime(t *testing.T) {
	for _, kind := range []string{"memory", "postgres"} {
		for _, mode := range []string{"quiet", "lookup"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				f := leaseCatalog(t, kind)
				if mode == "quiet" {
					f.clock.now = time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)
					a := returnGuardOpening(t, f, true)
					nextReturnEpisode(t, f, false)
					requireReturnDrain(t, f, DrainResult{Sent: 1}, 1)
					f.clock.Advance(24 * time.Hour)
					replayOriginalNotice(t, f, a)
					f.clock.Advance(6 * time.Hour)
					checkExpiredDelivery(t, f, a)
					return
				}
				checkLookupExpiration(t, f)
			})
		}
	}
}

func checkLookupExpiration(t *testing.T, f *subscriptionCatalog) {
	t.Helper()
	a := returnGuardOpening(t, f, false)
	f.clock.Advance(24*time.Hour - 15*time.Second)
	first := claimReturnOpening(t, f)
	nextReturnEpisode(t, f, false)
	failReturnLookup(t, f.d, first, f.clock.Now(), errors.New("temporary channel lookup"))
	requireReturnDrain(t, f, DrainResult{Sent: 1}, 1)
	f.clock.Advance(10 * time.Second)
	replayOriginalNotice(t, f, a)
	requireReturnDrain(t, f, DrainResult{}, 1)
	f.clock.Advance(20 * time.Second)
	checkExpiredDelivery(t, f, a)
}

func checkExpiredDelivery(t *testing.T, f *subscriptionCatalog, a Event) {
	t.Helper()
	got := f.drain(t)
	if got.Sent+got.Retried+got.Failed+got.Reminders != 0 || f.sink.callCount() != 1 {
		t.Fatalf("ordinary replay restarted the opening lifetime: %+v", got)
	}
	checkReturnRows(t, f, OutboxEntry{DedupKey: a.DedupKey}, "pending", 0)
	checkReturnRows(t, f, OutboxEntry{DedupKey: a.DedupKey}, "sent", 1)
	restartChannelClock(t, f)
	resumeReturnGuard(t, f, a)
	requireReturnDrain(t, f, DrainResult{}, 1)
}
