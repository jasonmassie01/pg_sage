package urgency

import (
	"cmp"
	"time"
)

// Item is what decides the place of an issue in a list.
type Item struct {
	Urgency     Urgency
	By          *time.Time
	Horizon     string        // used when By is nil
	SavedPerDay time.Duration // database time a fix would save per day
}

// Compare sorts issues, most important first: urgency, then a known deadline
// before none and an earlier one before a later one, then this week before this
// month, then time saved per day.
func Compare(a, b Item) int {
	return cmp.Or(cmp.Compare(b.Urgency.Rank(), a.Urgency.Rank()), compareBy(a.By, b.By),
		cmp.Compare(horizonRank(a.Horizon), horizonRank(b.Horizon)),
		cmp.Compare(b.SavedPerDay, a.SavedPerDay))
}

func horizonRank(horizon string) int {
	switch horizon {
	case ThisWeek:
		return 0
	case ThisMonth:
		return 1
	}
	return 2
}

func compareBy(a, b *time.Time) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return 1
	case b == nil:
		return -1
	}
	return a.Compare(*b)
}
