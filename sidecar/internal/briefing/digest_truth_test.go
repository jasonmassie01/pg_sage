package briefing

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/notify"
	"github.com/pg-sage/sidecar/internal/outcomes"
)

// Rendering has no shared state. The real concurrent claim path is exercised
// in TestDigestDB_TwoFlapsSendOnce. No outbound provider is used.
func TestDigestDecisionUnavailableIsNotZero(t *testing.T) {
	err := errors.New("internal-only")
	d := BuildDigest(DigestInput{Database: "synthetic", Window: digestWindow,
		OutcomesErr: err, InboxErr: err, HeldBackErr: err, DBAHourRateUSD: 150})
	if d.Empty() || len(d.Gaps) != 3 || d.Counts.SavedDollars != nil {
		t.Errorf("unread data cannot establish a dollar amount or an empty digest: %+v", d.Counts)
	}
	for _, bad := range []string{"Nothing changed", "0 changes", "0 verified", "0 DBA hours",
		"0 items", "0 held back", "internal-only"} {
		if strings.Contains(d.Text(), bad) {
			t.Errorf("unread data reported %q", bad)
		}
	}
	if !strings.Contains(strings.ToLower(d.Headline), "incomplete") {
		t.Fatalf("subject lacks the warning: %q", d.Headline)
	}
}

func TestDigestDecisionTruncated(t *testing.T) {
	in := happyInput()
	in.Outcomes.Truncated = true
	d := BuildDigest(in)
	if len(d.Gaps) == 0 || !strings.Contains(strings.ToLower(d.Headline), "incomplete") ||
		!strings.Contains(strings.ToLower(d.Sections[0].Summary), "at least") {
		t.Fatalf("capped data shown as complete: %s", d.Text())
	}
}

func TestDigestDecisionRegressedBelowFold(t *testing.T) {
	var rows []outcomes.Row
	for i := 1; i <= maxSectionItems; i++ {
		rows = append(rows, outcomes.Row{ActionID: int64(i), What: "Refresh statistics",
			Verdict: outcomes.VerdictPending})
	}
	rows = append(rows, outcomes.Row{ActionID: 42, What: "Add an index",
		Verdict: outcomes.VerdictRegressed, RollbackState: outcomes.RollbackFailed,
		SavedHours: hours(20)})
	d := BuildDigest(DigestInput{Window: digestWindow,
		Outcomes: outcomes.Result{Rows: rows, Summary: outcomes.Summarize(rows)}})
	if d.Counts.Changes != maxSectionItems+1 || d.Counts.SavedHours != 0 ||
		!strings.Contains(strings.ToLower(d.Headline), "regress") {
		t.Errorf("first glance hides a regression or claims its savings: %+v", d.Counts)
	}
	if len(d.Sections[0].Items) > maxSectionItems || !strings.Contains(d.Text(), "#42") ||
		!strings.Contains(strings.ToLower(d.Text()), "rollback failed") {
		t.Fatalf("the first page displaced the actionable result: %s", d.Text())
	}
}

func TestDigestDecisionModelCannotEraseIncompleteCoverage(t *testing.T) {
	in := happyInput()
	in.Inbox.LowerBound = true
	w, _ := headlineWorker(t, &fakeModel{reply: chatReply("All done, no action needed.")})
	d := BuildDigest(in)
	w.digestHeadline(t.Context(), &d)
	if d.HeadlineSource != HeadlineDeterministic ||
		!strings.Contains(strings.ToLower(d.Headline), "incomplete") ||
		!strings.Contains(strings.ToLower(d.Headline), "at least 2") {
		t.Fatalf("model overrode incomplete coverage: %s", d.Headline)
	}
}

type brokenRule struct{ recordingNotifier }

func (*brokenRule) EnsureDefaultRule(context.Context, string) (bool, error) {
	return false, errors.New("cannot read rules at https://sink.invalid/no-store")
}

func TestDigestDecisionRoutingFailureIsNotOptOut(t *testing.T) {
	var logs logSink
	n := &brokenRule{}
	w := &Worker{notifier: n, logFn: logs.fn}
	out := map[string]Delivery{"stdout": delivered(DeliverySent, "")}
	missed := w.notifyDigest(t.Context(), sampleSend(), out)
	got := out[deliveryKeyNotifications]
	if !missed || got.Status != DeliveryError || !strings.Contains(got.Error, "rules") ||
		strings.Contains(fmt.Sprint(out, logs.joined()), "no-store") {
		t.Fatalf("routing error misrepresented or exposed: missed %t, status %s", missed, got.Status)
	}
	if len(n.sent()) != 1 {
		t.Fatal("must still check explicit rules exactly once")
	}
}

func TestDigestDecisionFailedChannelRemainsDistinctFromStdout(t *testing.T) {
	n := &recordingNotifier{result: []notify.ChannelOutcome{{
		ChannelID: 7, Channel: "stdout", Status: notify.OutcomeError, Error: "HTTP 503",
	}}}
	w := &Worker{notifier: n, logFn: noopLog}
	out := map[string]Delivery{"stdout": delivered(DeliverySent, "")}
	if !w.notifyDigest(t.Context(), sampleSend(), out) || len(out) != 2 {
		t.Fatalf("channel name overwrote stdout or reported external success: %+v", out)
	}
	if out["stdout"].Status != DeliverySent {
		t.Fatal("local print outcome was replaced")
	}
	for _, receipt := range out {
		if receipt.Status == DeliveryError && receipt.Error == "HTTP 503" {
			return
		}
	}
	t.Fatal("the external failure disappeared")
}
