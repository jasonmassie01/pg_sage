package briefing

import "strings"

type dailyGaps struct {
	outcomesMissing, outcomesPartial bool
	attention, held                  bool
}

func morningCounts(d Digest) (DigestCounts, dailyGaps) {
	c := d.Counts
	g := morningGaps(d)
	c.NeedsYouLowerBound = c.NeedsYouLowerBound || g.attention
	c.HeldBackLowerBound = c.HeldBackLowerBound || g.held
	c.Incomplete = c.Incomplete || len(d.Gaps) > 0 || g.attention || g.held
	return c, g
}

// Gaps contain fixed digest messages, never source errors. Unknown messages
// keep the note incomplete, without inventing a cause or repeating raw text.
func morningGaps(d Digest) dailyGaps {
	g := dailyGaps{attention: d.Counts.NeedsYouLowerBound, held: d.Counts.HeldBackLowerBound}
	for _, gap := range d.Gaps {
		s := strings.ToLower(gap)
		switch {
		case strings.Contains(s, "outcome"):
			if strings.Contains(s, "only part") || strings.Contains(s, "partial") {
				g.outcomesPartial = true
			} else if strings.Contains(s, "unavailable") || strings.Contains(s, "could not be read") {
				g.outcomesMissing = true
			}
		case strings.Contains(s, "inbox") || strings.Contains(s, "attention count"):
			g.attention = true
		case strings.Contains(s, "held-back"):
			g.held = true
		}
	}
	return g
}

func (g dailyGaps) text() string {
	var labels []string
	if g.outcomesMissing {
		labels = append(labels, "Work outcomes missing.")
	} else if g.outcomesPartial {
		labels = append(labels, "Work outcomes are partial.")
	}
	if g.attention {
		labels = append(labels, "Attention count incomplete.")
	}
	if g.held {
		labels = append(labels, "Held-back count incomplete.")
	}
	if len(labels) == 0 {
		return "Checks incomplete."
	}
	return strings.Join(labels, " ")
}

// Keep the highest priority and one example per kind of incomplete report.
// Use the remaining slots for the next most urgent databases in sorted order.
func morningPicks(review []morningItem) []morningItem {
	if len(review) <= 4 {
		return review
	}
	keep := map[int]bool{0: true}
	// A partial ledger still supplies some evidence. Reserve a name for
	// a completely missing report even if partial data appeared earlier.
	missing, partial, attention, held := -1, -1, -1, -1
	for i, item := range review {
		g := item.gaps
		if missing < 0 && g.outcomesMissing {
			missing = i
		}
		if partial < 0 && g.outcomesPartial {
			partial = i
		}
		if attention < 0 && g.attention {
			attention = i
		}
		if held < 0 && g.held {
			held = i
		}
	}
	for _, i := range []int{missing, attention, held, partial} {
		if i >= 0 && len(keep) < 4 {
			keep[i] = true
		}
	}
	for i := 0; len(keep) < 4; i++ {
		keep[i] = true
	}
	picks := make([]morningItem, 0, 4)
	for i, item := range review {
		if keep[i] {
			picks = append(picks, item)
		}
	}
	return picks
}
