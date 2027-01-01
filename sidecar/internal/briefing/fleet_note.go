package briefing

import (
	"fmt"
	"sort"
	"strings"
)

// For a daily fleet note prioritize exceptions over the alphabetical list.
// The full per-database notes stay available in the dashboard.
func fleetMorning(parts []rollupPart) string {
	var totals DigestCounts
	var review []morningItem
	for _, p := range parts {
		c := p.digest.Counts
		totals.Changes += c.Changes
		totals.Earlier += c.Earlier
		totals.GateChanges += c.GateChanges
		totals.Verified += c.Verified
		totals.Reverted += c.Reverted
		totals.Regressed += c.Regressed
		totals.RecoveryReview += c.RecoveryReview
		totals.NeedsYou += c.NeedsYou
		totals.HeldBack += c.HeldBack
		totals.Inconclusive += c.Inconclusive
		totals.Pending += c.Pending
		totals.NeedsYouLowerBound = totals.NeedsYouLowerBound || c.NeedsYouLowerBound
		totals.HeldBackLowerBound = totals.HeldBackLowerBound || c.HeldBackLowerBound
		incomplete := c.Incomplete || len(p.digest.Gaps) > 0 ||
			c.NeedsYouLowerBound || c.HeldBackLowerBound
		totals.Incomplete = totals.Incomplete || incomplete
		if rank, why := morningReason(c, incomplete); rank > 0 {
			if incomplete && rank != 1 {
				why += " Checks incomplete."
			}
			review = append(review, morningItem{p.database, why, rank})
		}
	}
	sort.Slice(review, func(i, j int) bool {
		a, b := review[i].rank, review[j].rank
		if a != b {
			return a > b
		}
		return review[i].name < review[j].name
	})
	return writeMorning(len(parts), totals, review)
}

type morningItem struct {
	name, reason string
	rank         int
}

func writeMorning(count int, totals DigestCounts, review []morningItem) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# pg_sage fleet digest · %d databases\n", count)
	if totals.Incomplete {
		b.WriteString("Some checks are incomplete. Counts may be low.\n")
	}
	for _, p := range review[:min(4, len(review))] {
		name := p.name
		if strings.ContainsAny(name, "\r\n\t") {
			name = fmt.Sprintf("%q", name)
		}
		if name == "" {
			name = "(unnamed database)"
		}
		fmt.Fprintf(&b, "- %s · %s\n", name, p.reason)
	}
	if n := len(review) - 4; n > 0 {
		fmt.Fprintln(&b, plural(n, "more database needs review.", "more databases need review."))
	}
	fmt.Fprintf(&b, "\nAcross these reports · %s.\n", morningTotals(totals))
	b.WriteString("See individual digests for details.\n")
	return b.String()
}

func morningReason(c DigestCounts, incomplete bool) (int, string) {
	switch {
	case c.Regressed > 0:
		return 7, fmt.Sprintf("%d regressed. Check what got worse.", c.Regressed)
	case c.RecoveryReview > 0:
		return 6, plural(c.RecoveryReview, "recovery needs review.", "recoveries need review.")
	case c.Reverted > 0:
		return 5, fmt.Sprintf("%d reverted. Check the outcome.", c.Reverted)
	case c.NeedsYou > 0:
		text := plural(c.NeedsYou, "item needs you.", "items need you.")
		return 4, morningBound(text, c.NeedsYouLowerBound)
	case c.Inconclusive > 0 || c.Pending > 0:
		return 3, fmt.Sprintf("%d inconclusive, %d pending.", c.Inconclusive, c.Pending)
	case c.HeldBack > 0:
		text := fmt.Sprintf("%d held back. Check why.", c.HeldBack)
		return 2, morningBound(text, c.HeldBackLowerBound)
	case incomplete:
		return 1, "Checks incomplete. Find the missing results."
	}
	return 0, ""
}

func morningBound(text string, lower bool) string {
	if lower {
		return "at least " + text
	}
	return text
}

func morningTotals(c DigestCounts) string {
	pieces := []string{plural(c.Changes, "change", "changes"), fmt.Sprintf("%d verified", c.Verified)}
	for _, item := range []struct {
		n     int
		label string
		lower bool
	}{
		{c.Regressed, "regressed", false}, {c.RecoveryReview, "for recovery review", false},
		{c.Earlier, "updates on earlier work", false}, {c.GateChanges, "model gate changes", false},
		{c.Reverted, "reverted", false}, {c.Inconclusive, "inconclusive", false},
		{c.Pending, "pending", false}, {c.NeedsYou, "for you", c.NeedsYouLowerBound},
		{c.HeldBack, "held back", c.HeldBackLowerBound},
	} {
		if item.n <= 0 {
			continue
		}
		text := fmt.Sprintf("%d %s", item.n, item.label)
		pieces = append(pieces, morningBound(text, item.lower))
	}
	return strings.Join(pieces, ", ")
}
