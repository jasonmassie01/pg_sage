package permission

import "time"

const (
	day    = 24 * time.Hour
	memory = 30 * day // how long an undone change or a declined offer counts
)

// LearningDay is the day of the learning week: 1 on the first day, 8 or more
// once the week is over, 0 when watching has not started.
func LearningDay(started, now time.Time) int {
	if started.IsZero() || now.Before(started) {
		return 0
	}
	return int(now.Sub(started)/day) + 1
}

// SteppedBack reports two undone changes of one kind within 30 days. undone
// holds the times at which changes of that kind were undone.
func SteppedBack(undone []time.Time, now time.Time) bool {
	recent := 0
	for _, t := range undone {
		if age := now.Sub(t); age >= 0 && age < memory {
			recent++
		}
	}
	return recent >= 2
}

// ShouldOffer reports whether Home shows the one offer to move from "ask" to
// "act": after the learning week, and not again for 30 days after a no.
func ShouldOffer(level Permission, started, declined, now time.Time) bool {
	if level != AskMe || LearningDay(started, now) <= LearnDays {
		return false
	}
	return declined.IsZero() || now.Sub(declined) >= memory
}
