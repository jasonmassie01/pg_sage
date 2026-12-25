package briefing

import (
	"fmt"
	"math"
	"strings"

	"github.com/pg-sage/sidecar/internal/outcomes"
)

// Read failures and partial counts are facts. They travel with the digest
// and participate in deduplication, without the underlying database errors.
func digestGaps(in DigestInput) []string {
	gaps := []string{}
	for _, gap := range []struct {
		err  error
		name string
	}{{in.OutcomesErr, "the outcome ledger"}, {in.InboxErr, "the inbox"},
		{in.HeldBackErr, "the held-back decisions"},
		{in.GateNotesErr, "the review model gate"}} {
		if gap.err != nil {
			gaps = append(gaps, gap.name+" could not be read")
		}
	}
	if in.Outcomes.Truncated || len(in.Outcomes.Errors) > 0 {
		gaps = append(gaps, "Only part of the outcome ledger was available.")
	}
	if in.TimingUncertain {
		gaps = append(gaps, "Some activity could not be dated reliably. Check Changes.")
	}
	if in.Inbox != nil && in.Inbox.LowerBound {
		gaps = append(gaps, "The Inbox is incomplete. Check it for outstanding decisions.")
	}
	if in.HeldBackLowerBound {
		gaps = append(gaps, "Only part of the held-back list was available.")
	}
	return gaps
}

func (d *Digest) qualifySections(in DigestInput) {
	for i := range d.Sections {
		s := &d.Sections[i]
		switch s.Key {
		case SectionDid, SectionVerified, SectionSaved:
			if in.OutcomesErr != nil {
				s.Summary, s.Items = "Unavailable", []SectionItem{}
			} else if in.Outcomes.Truncated || len(in.Outcomes.Errors) > 0 {
				if s.Key == SectionDid {
					s.Summary = "at least " + s.Summary
				} else {
					s.Summary = "Partial data. " + s.Summary
				}
			} else if s.Key == SectionSaved && d.Counts.Earlier > 0 {
				s.Summary = "New changes only. " + s.Summary
			}
		case SectionNeedsYou:
			if in.InboxErr != nil {
				s.Summary, s.Items = "Unavailable", []SectionItem{}
			} else if d.Counts.NeedsYouLowerBound && d.Counts.NeedsYou == 0 {
				s.Summary = "Incomplete. Check the Inbox."
			}
		case SectionCouldNot:
			if in.HeldBackErr != nil {
				s.Summary, s.Items = "Unavailable", []SectionItem{}
			} else if in.HeldBackLowerBound {
				s.Summary = "at least " + s.Summary
			}
		}
	}
}

func recoveryUnconfirmed(r outcomes.Row) bool {
	switch r.RollbackState {
	case outcomes.RollbackFailed, outcomes.RollbackInProgress, "rollback_skipped", "rollback_withheld":
		return true
	}
	return r.Verdict == outcomes.VerdictRegressed && r.RollbackState != outcomes.RollbackRolledBack
}

func (c *DigestCounts) noteRisk(r outcomes.Row) {
	if r.Verdict == outcomes.VerdictRegressed {
		c.Regressed++
	}
	if recoveryUnconfirmed(r) {
		c.RecoveryReview++
	}
}

// The activity read only returns stamped credit for successful actions.
// Do not carry that stamp across adverse plan verdicts or reversals.
func creditable(r outcomes.Row) bool {
	return r.SavedHours != nil && *r.SavedHours > 0 && !math.IsInf(*r.SavedHours, 0) &&
		r.RollbackState != outcomes.RollbackRolledBack && !recoveryUnconfirmed(r)
}

// A long run of routine changes must not push failed recovery off the page.
// Keep the ledger order within each group. Never include SQL or reason text.
func digestItems(rows []outcomes.Row, earlier bool) []SectionItem {
	items := make([]SectionItem, 0, min(maxSectionItems, len(rows)))
	for _, urgent := range []bool{true, false} {
		for _, r := range rows {
			if len(items) == maxSectionItems {
				return items
			}
			if recoveryUnconfirmed(r) != urgent {
				continue
			}
			label := r.What
			if r.ActionID > 0 {
				label = fmt.Sprintf("#%d %s", r.ActionID, label)
			}
			detail := actionDetail(r)
			if earlier && creditable(r) {
				detail += fmt.Sprintf(". Current credit: %s DBA hours", formatHours(*r.SavedHours))
			}
			items = append(items, SectionItem{Label: label, Detail: detail})
		}
	}
	return items
}

func actionDetail(r outcomes.Row) string {
	verdict := strings.ReplaceAll(r.Verdict, "_", " ")
	switch r.RollbackState {
	case outcomes.RollbackRolledBack:
		return verdict + ", rolled back"
	case outcomes.RollbackFailed:
		return verdict + ". Rollback failed. Review recovery in Changes."
	case outcomes.RollbackInProgress:
		return verdict + ". Recovery is unconfirmed. Review the attempt in Changes."
	case "rollback_skipped", "rollback_withheld":
		return verdict + ", " + strings.ReplaceAll(r.RollbackState, "_", " ") +
			". Review recovery in Changes."
	}
	if r.Verdict == outcomes.VerdictRegressed {
		return verdict + ". No reversal confirmed. Review the change."
	}
	return verdict
}
