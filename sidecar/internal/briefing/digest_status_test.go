package briefing

import (
	"strings"
	"testing"

	"github.com/pg-sage/sidecar/internal/outcomes"
)

// These are pure message projections. Database, router and concurrent leader
// behavior are covered separately in digest_replay_db_test.go.
func TestDigestStatusUnconfirmedRecovery(t *testing.T) {
	for _, tt := range []struct{ state, cue string }{
		{outcomes.RollbackInProgress, "Recovery is unconfirmed"},
		{"rollback_withheld", "rollback withheld"},
		{"rollback_skipped", "rollback skipped"},
		{outcomes.RollbackAvailable, "No reversal confirmed"},
		{outcomes.RollbackNotReversible, "No reversal confirmed"},
	} {
		t.Run(tt.state, func(t *testing.T) {
			in := DigestInput{Database: "catalog", Window: digestWindow,
				Inbox: &InboxCounts{}, Earlier: []outcomes.Row{{
					ActionID: 9223372036854775807, What: "Change retention",
					Verdict: outcomes.VerdictRegressed, RollbackState: tt.state,
					SavedHours: hours(30),
				}}}
			d := BuildDigest(in)
			text := d.Text()
			if d.Empty() || d.Counts.Earlier != 1 || d.Counts.RecoveryReview != 1 ||
				d.Counts.Changes != 0 || d.Counts.SavedHours != 0 ||
				!strings.Contains(d.Headline, "recovery needs review") ||
				!strings.Contains(text, "#9223372036854775807 Change retention") ||
				!strings.Contains(text, tt.cue) || strings.Contains(text, "Current credit") {
				t.Fatalf("wrong recovery disposition: %s", text)
			}
		})
	}
}

func TestDigestStatusLowerBoundsAndMissingTime(t *testing.T) {
	in := DigestInput{Window: digestWindow, Inbox: &InboxCounts{}, HeldBack: heldBack(),
		HeldBackLowerBound: true, TimingUncertain: true}
	d := BuildDigest(in)
	if d.Empty() || !d.Counts.Incomplete || !d.Counts.HeldBackLowerBound ||
		!strings.Contains(d.Headline, "at least 3 held back") ||
		!strings.Contains(d.Text(), "Could not do and why: at least 3 held back") ||
		!strings.Contains(d.Text(), "could not be dated reliably") || len(d.Gaps) != 2 {
		t.Fatalf("missing uncertainty or lower bound: %s", d.Text())
	}
	in.HeldBackLowerBound = false
	in.TimingUncertain = false
	complete := BuildDigest(in)
	if complete.Hash == d.Hash || complete.Counts.Incomplete || len(complete.Gaps) != 0 ||
		strings.Contains(complete.Text(), "at least") {
		t.Fatalf("a now complete source cannot be suppressed as unchanged: %s", complete.Text())
	}
}
