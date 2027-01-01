package briefing

import (
	"fmt"
	"sort"
	"strings"
)

// A daily note names the first concern, preserves evidence gaps and then
// totals the reported work. Never treat a missing outcome as a known zero.
func fleetMorning(parts []rollupPart) string {
	var totals DigestCounts
	var review []morningItem
	var missing int
	for _, p := range parts {
		c, gaps := morningCounts(p.digest)
		if gaps.outcomesMissing {
			missing++
		}
		addMorning(&totals, c)
		rank, why := morningReason(c)
		if c.Incomplete {
			why = strings.TrimSpace(why + " " + gaps.text())
			if c.Regressed == 0 {
				rank = 8
				if gaps.outcomesMissing || gaps.outcomesPartial {
					rank = 9
				}
			}
		}
		if rank > 0 {
			review = append(review, morningItem{p.database, why, rank, gaps})
		}
	}
	sort.Slice(review, func(i, j int) bool {
		if review[i].rank != review[j].rank {
			return review[i].rank > review[j].rank
		}
		return review[i].name < review[j].name
	})
	note := writeMorning(len(parts), totals, review, missing == len(parts))
	if len(parts) <= 4 {
		return note + morningSections(parts)
	}
	return note
}

// Keep small daily fleets scannable without dropping their named sections.
func morningSections(parts []rollupPart) string {
	var b strings.Builder
	for _, p := range parts {
		c, gaps := morningCounts(p.digest)
		fmt.Fprintf(&b, "\n## %s\n\n", morningName(p.database))
		if gaps.outcomesPartial && !gaps.outcomesMissing {
			b.WriteString("Partial work report. ")
		}
		b.WriteString(morningTotals(c, gaps.outcomesMissing) + ".")
		if !gaps.outcomesMissing && c.SavedHours > 0 {
			fmt.Fprintf(&b, " %.1f DBA hours saved.", c.SavedHours)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func addMorning(t *DigestCounts, c DigestCounts) {
	t.Changes += c.Changes
	t.Earlier += c.Earlier
	t.GateChanges += c.GateChanges
	t.Verified += c.Verified
	t.Reverted += c.Reverted
	t.Regressed += c.Regressed
	t.RecoveryReview += c.RecoveryReview
	t.NeedsYou += c.NeedsYou
	t.HeldBack += c.HeldBack
	t.Inconclusive += c.Inconclusive
	t.Pending += c.Pending
	t.NeedsYouLowerBound = t.NeedsYouLowerBound || c.NeedsYouLowerBound
	t.HeldBackLowerBound = t.HeldBackLowerBound || c.HeldBackLowerBound
	t.Incomplete = t.Incomplete || c.Incomplete
}

type morningItem struct {
	name, reason string
	rank         int
	gaps         dailyGaps
}

func morningName(name string) string {
	if strings.ContainsAny(name, "\r\n\t") {
		return fmt.Sprintf("%q", name)
	}
	if strings.TrimSpace(name) == "" {
		return "(unnamed database)"
	}
	return name
}

func writeMorning(count int, totals DigestCounts, review []morningItem, unknown bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# pg_sage fleet digest · %d databases\n", count)
	if len(review) == 0 {
		b.WriteString("No review items reported.\n")
	}
	picks := morningPicks(review)
	for i, p := range picks {
		prefix := "-"
		if i == 0 {
			prefix = "First check"
		}
		fmt.Fprintf(&b, "%s %s · %s\n", prefix, morningName(p.name), p.reason)
	}
	if n := len(review) - len(picks); n > 0 {
		if hasPartialWork(review) && !hasPartialWork(picks) {
			b.WriteString("Some other work outcomes are partial.\n")
		}
		fmt.Fprintln(&b, plural(n, "more database needs review.", "more databases need review."))
	}
	if totals.Incomplete {
		b.WriteString("Some checks are incomplete. Counts may be low.\n")
	}
	fmt.Fprintf(&b, "\nAcross these reports · %s.\n", morningTotals(totals, unknown))
	b.WriteString("See individual digests for details.\n")
	return b.String()
}

func hasPartialWork(items []morningItem) bool {
	for _, item := range items {
		if item.gaps.outcomesPartial {
			return true
		}
	}
	return false
}

func morningReason(c DigestCounts) (int, string) {
	switch {
	case c.Regressed > 0:
		return 10, fmt.Sprintf("%d regressed. Check what got worse.", c.Regressed)
	case c.RecoveryReview > 0:
		return 6, plural(c.RecoveryReview, "recovery needs review.", "recoveries need review.")
	case c.NeedsYou > 0:
		text := plural(c.NeedsYou, "item needs you.", "items need you.")
		return 5, morningBound(text, c.NeedsYouLowerBound)
	case c.Reverted > 0:
		return 4, fmt.Sprintf("%d reverted. Check the outcome.", c.Reverted)
	case c.Inconclusive > 0 || c.Pending > 0:
		return 3, fmt.Sprintf("%d inconclusive, %d pending.", c.Inconclusive, c.Pending)
	case c.HeldBack > 0:
		text := fmt.Sprintf("%d held back. Check why.", c.HeldBack)
		return 2, morningBound(text, c.HeldBackLowerBound)
	}
	return 0, ""
}

func morningBound(text string, lower bool) string {
	if lower {
		return "at least " + text
	}
	return text
}

func morningTotals(c DigestCounts, unknown bool) string {
	pieces := []string{plural(c.Changes, "change", "changes"), fmt.Sprintf("%d verified", c.Verified)}
	if unknown {
		pieces = []string{"Work outcomes unknown"}
	}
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
